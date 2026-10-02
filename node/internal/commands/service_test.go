package commands

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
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

// delta is everything this call made visible from seq head, one row as "type" or
// "type:state". A WHOLE-delta comparison is what proves "one commit": every Commit in this
// package follows an append inside its transaction, so a second commit appends again. A tail
// slice proves nothing of the kind — it cannot see a row added in front of the slice.
func delta(t *testing.T, st *events.Store, head int64) (out []string) {
	t.Helper()
	evs, err := st.Read(ctx, head)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range evs {
		row := e.Type
		if e.Type == transitioned {
			var p struct{ State State }
			if err := json.Unmarshal(e.Payload, &p); err != nil {
				t.Fatalf("row %d is not a transition payload: %v", e.Seq, err)
			}
			row += ":" + string(p.State)
		}
		out = append(out, row)
	}
	return out
}

// The idle branch writes the provider event, EXECUTING and SUCCEEDED in ONE commit:
// nothing is visible and no waiter wakes before it, and the log gains exactly those three
// rows and nothing else.
func TestIngestIdleCommitsOnce(t *testing.T) {
	f := fake.New()
	svc, st := newService(t, f)
	id := ackCommand(t, svc, f)
	head, err := st.Head(ctx)
	if err != nil {
		t.Fatal(err)
	}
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
	// Deliberately no "and only once" check on Changed: fire() closes the channel and swaps
	// in a fresh one, so a post-run Changed() is open whether this Ingest committed once or
	// twice. A mutant that commits an empty second transaction after the real one survives
	// every Changed-based check in this package. The log is the only honest witness, so the
	// count is asserted there instead.
	if state, _ := st.LatestState(ctx, id); state != string(Succeeded) {
		t.Fatalf("newest state is %s, want SUCCEEDED", state)
	}
	want := []string{
		"provider.session.status",
		"command.transitioned:EXECUTING",
		"command.transitioned:SUCCEEDED",
	}
	if got := delta(t, st, head); !reflect.DeepEqual(got, want) {
		t.Fatalf("the rows this Ingest made visible:\n got %v\nwant %v", got, want)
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

// --- startup recovery + approval exclusivity (batch 2B) ---------------------
//
// crashThrough leaves a command for pid at the end of the given chain, exactly as a
// process that died mid-command would: the fake knows the permission (and reports s1
// busy), and the log holds the asked row plus one transition per state in the chain.
func crashThrough(t *testing.T, svc *Service, f *fake.Fake, pid string, chain ...State) string {
	t.Helper()
	f.Ask("s1", pid)
	if err := svc.Ingest(ctx, provider.Event{Type: provider.PermissionAsked, SessionID: "s1", PermissionID: pid}); err != nil {
		t.Fatal(err)
	}
	id := "cmd-" + pid
	c := &cmd{payload{CommandID: id, Kind: kind, PermissionID: pid, Reply: provider.Once}, "s1"}
	for _, to := range chain {
		if err := svc.step(ctx, nil, c, to, nil); err != nil {
			t.Fatal(err)
		}
	}
	return id
}

// idleAt flips the fake's status for sid to idle without ingesting the event, the way a
// finished run looks at recovery time when the stream never drained.
func idleAt(f *fake.Fake, sid string) { f.Emit(statusEvent(sid, "idle")) }

// cmdTrail is the state chain a command went through, in order.
func cmdTrail(t *testing.T, st *events.Store, cmdID string) []string {
	t.Helper()
	evs, err := st.Read(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range evs {
		if e.Type == transitioned && e.CorrelationID == cmdID {
			var p payload
			if err := json.Unmarshal(e.Payload, &p); err != nil {
				t.Fatal(err)
			}
			out = append(out, string(p.State))
		}
	}
	return out
}

func wantTrail(t *testing.T, st *events.Store, cmdID string, want ...State) {
	t.Helper()
	got := cmdTrail(t, st, cmdID)
	w := make([]string, len(want))
	for i, s := range want {
		w[i] = string(s)
	}
	if !reflect.DeepEqual(got, w) {
		t.Fatalf("command %s trail\n got %v\nwant %v", cmdID, got, w)
	}
}

func latestPayload(t *testing.T, st *events.Store, cmdID string) payload {
	t.Helper()
	last, ok, err := st.Latest(ctx, cmdID)
	if err != nil || !ok {
		t.Fatalf("Latest(%s) ok=%v err=%v", cmdID, ok, err)
	}
	var p payload
	if err := json.Unmarshal(last.Payload, &p); err != nil {
		t.Fatal(err)
	}
	return p
}

// slowTruth answers nothing about the world: both truth queries block until their
// context ends, like an unreachable provider endpoint.
type slowTruth struct{ slow }

func (s slowTruth) UnresolvedPermissions(c context.Context) ([]string, error) {
	return nil, s.wait(c)
}
func (s slowTruth) SessionStatusMap(c context.Context) (map[string]string, error) {
	return nil, s.wait(c)
}

// A permission the provider still lists as unresolved never got its reply: the command
// ends FAILED recovery_interrupted, recovery sends no reply, and the permission is
// approvable again.
func TestRecoveryUnresolvedFailsAndStaysApprovable(t *testing.T) {
	f := fake.New()
	svc, st := newService(t, f)
	id := crashThrough(t, svc, f, "p1", Requested, Accepted, Dispatched)
	if err := svc.RunRecovery(ctx); err != nil {
		t.Fatal(err)
	}
	wantTrail(t, st, id, Requested, Accepted, Dispatched, Failed)
	if p := latestPayload(t, st, id); p.ErrorCode != "recovery_interrupted" || p.ErrorMessage == "" {
		t.Fatalf("FAILED payload %+v, want error_code recovery_interrupted and a non-empty error_message", p)
	}
	if len(f.Calls) != 0 {
		t.Fatalf("recovery sent a reply: %+v", f.Calls)
	}
	f.OnReply = func(fake.Call) ([]provider.Event, error) { return nil, nil }
	id2, err := svc.Approve(ctx, "p1", provider.Once)
	if err != nil {
		t.Fatal(err)
	}
	wantTrail(t, st, id2, Requested, Accepted, Dispatched, Acknowledged)
	if len(f.Calls) != 1 {
		t.Fatalf("provider calls %+v, want exactly one reply on the retry", f.Calls)
	}
}

// The reply landed and the session finished: DISPATCHED→ACKNOWLEDGED→EXECUTING→SUCCEEDED,
// exactly three rows with nothing between them, and a fault before the last two leaves
// nothing at all. The fault subtest is what pins "one commit": Changed() cannot report a
// second commit, because both commits would land before it could be read.
func TestRecoveryResolvedIdleCompletesInOneCommit(t *testing.T) {
	t.Run("three contiguous rows", func(t *testing.T) {
		f := fake.New()
		svc, st := newService(t, f)
		id := crashThrough(t, svc, f, "p1", Requested, Accepted, Dispatched)
		f.ResolveExternally("p1") // the reply landed; the event is never drained
		idleAt(f, "s1")           // ...and the session finished
		head, err := st.Head(ctx)
		if err != nil {
			t.Fatal(err)
		}
		woken := st.Changed()
		if err := svc.RunRecovery(ctx); err != nil {
			t.Fatal(err)
		}
		wantTrail(t, st, id, Requested, Accepted, Dispatched, Acknowledged, Executing, Succeeded)
		evs, _ := st.ReadN(ctx, head, 10)
		if len(evs) != 3 {
			t.Fatalf("recovery appended %d rows, want exactly 3", len(evs))
		}
		for i, e := range evs {
			if e.Seq != evs[0].Seq+int64(i) {
				t.Fatalf("row %d has seq %d, want %d: something was written between them", i, e.Seq, evs[0].Seq+int64(i))
			}
		}
		if !isClosed(woken) {
			t.Fatal("the recovery transaction never woke Changed")
		}
	})
	t.Run("a fault mid-recovery leaves nothing", func(t *testing.T) {
		f := fake.New()
		svc, st := newService(t, f)
		id := crashThrough(t, svc, f, "p1", Requested, Accepted, Dispatched)
		f.ResolveExternally("p1")
		idleAt(f, "s1")
		before := types(t, st)
		woken := st.Changed()
		boom := errors.New("fault between the recovery steps")
		svc.injectFault = func() error { return boom }
		if err := svc.RunRecovery(ctx); !errors.Is(err, boom) {
			t.Fatalf("RunRecovery = %v, want the injected fault", err)
		}
		if got := types(t, st); !reflect.DeepEqual(got, before) {
			t.Fatalf("a faulted recovery left rows behind:\n got %v\nwant %v", got, before)
		}
		if state, _ := st.LatestState(ctx, id); state != string(Dispatched) {
			t.Fatalf("newest state is %s, want the untouched DISPATCHED", state)
		}
		if isClosed(woken) {
			t.Fatal("the rolled-back recovery woke a Changed waiter")
		}
	})
}

// The reply landed but the session is still working: recovery bridges DISPATCHED to
// ACKNOWLEDGED, writes no terminal row, and the live stream finishes the command.
func TestRecoveryResolvedBusyBridgesToAcknowledged(t *testing.T) {
	f := fake.New()
	svc, st := newService(t, f)
	id := crashThrough(t, svc, f, "p1", Requested, Accepted, Dispatched) // f.Ask left s1 busy
	f.ResolveExternally("p1")
	head, err := st.Head(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.RunRecovery(ctx); err != nil {
		t.Fatal(err)
	}
	wantTrail(t, st, id, Requested, Accepted, Dispatched, Acknowledged)
	if evs, _ := st.ReadN(ctx, head, 10); len(evs) != 1 {
		t.Fatalf("recovery appended %d rows, want only the ACKNOWLEDGED one", len(evs))
	}
	if p := latestPayload(t, st, id); p.State == Succeeded || p.State == Failed {
		t.Fatalf("recovery wrote the terminal state %s", p.State)
	}
	if err := svc.Ingest(ctx, statusEvent("s1", "idle")); err != nil { // the stream catches up
		t.Fatal(err)
	}
	if state, _ := st.LatestState(ctx, id); state != string(Succeeded) {
		t.Fatalf("after the stream idle the command is %s, want SUCCEEDED", state)
	}
	if head, err = st.Head(ctx); err != nil {
		t.Fatal(err)
	}
	if err := svc.RunRecovery(ctx); err != nil {
		t.Fatal(err)
	}
	if evs, _ := st.ReadN(ctx, head, 10); len(evs) != 0 {
		t.Fatalf("a later run wrote %d more rows for a settled command", len(evs))
	}
}

// Recovery is idempotent: repeated runs over a settled command append nothing, for
// both outcomes.
func TestRecoveryIdempotent(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(*fake.Fake)
	}{
		{"resolved and idle", func(f *fake.Fake) { f.ResolveExternally("p1"); idleAt(f, "s1") }},
		{"unresolved", func(*fake.Fake) {}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := fake.New()
			svc, st := newService(t, f)
			id := crashThrough(t, svc, f, "p1", Requested, Accepted, Dispatched)
			tc.setup(f)
			if err := svc.RunRecovery(ctx); err != nil {
				t.Fatal(err)
			}
			settled := latestPayload(t, st, id).State
			before := types(t, st)
			for range 3 {
				if err := svc.RunRecovery(ctx); err != nil {
					t.Fatal(err)
				}
			}
			if got := types(t, st); !reflect.DeepEqual(got, before) {
				t.Fatalf("re-runs appended %v, want %v", got, before)
			}
			if state, _ := st.LatestState(ctx, id); state != string(settled) {
				t.Fatalf("newest state is %s, want the settled %s", state, settled)
			}
		})
	}
}

// Only commands whose newest state is DISPATCHED are examined; a command that already
// left DISPATCHED is settled and must gain nothing.
func TestRecoveryOnlyTouchesDispatchedCommands(t *testing.T) {
	f := fake.New()
	svc, st := newService(t, f)
	settled := map[string][]State{}
	for _, tc := range []struct {
		pid   string
		chain []State
	}{
		{"p-req", []State{Requested}},
		{"p-acc", []State{Requested, Accepted}},
		{"p-ack", []State{Requested, Accepted, Dispatched, Acknowledged}},
		{"p-exe", []State{Requested, Accepted, Dispatched, Acknowledged, Executing}},
		{"p-suc", []State{Requested, Accepted, Dispatched, Acknowledged, Executing, Succeeded}},
	} {
		id := crashThrough(t, svc, f, tc.pid, tc.chain...)
		settled[id] = tc.chain
	}
	stranded := crashThrough(t, svc, f, "p-str", Requested, Accepted, Dispatched)
	f.ResolveExternally("p-str") // resolved, s1 still busy: one row, no terminal state
	head, err := st.Head(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.RunRecovery(ctx); err != nil {
		t.Fatal(err)
	}
	evs, err := st.ReadN(ctx, head, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 1 || evs[0].CorrelationID != stranded {
		t.Fatalf("recovery appended %d rows for %+v, want one, for the stranded command", len(evs), evs)
	}
	wantTrail(t, st, stranded, Requested, Accepted, Dispatched, Acknowledged)
	for id, chain := range settled {
		wantTrail(t, st, id, chain...)
	}
}

// afterRecoveryCommit is the per-command seam cmd/tsukuru stops a run at, so it must run
// exactly once per recovery that commits — not per step, not per run — and never for a
// run that recovered nothing. Without "once per command" there is no "between two commits"
// for a test to stand on.
func TestAfterRecoveryCommitFiresOncePerCommittedCommand(t *testing.T) {
	f := fake.New()
	svc, _ := newService(t, f)
	for _, pid := range []string{"p1", "p2"} {
		crashThrough(t, svc, f, pid, Requested, Accepted, Dispatched)
	}
	fired := 0
	svc.afterRecoveryCommit = func() { fired++ }

	if err := svc.RunRecovery(ctx); err != nil {
		t.Fatal(err)
	}
	if fired != 2 {
		t.Fatalf("the hook fired %d times over two stranded commands, want 2", fired)
	}
	if err := svc.RunRecovery(ctx); err != nil {
		t.Fatal(err)
	}
	if fired != 2 {
		t.Fatalf("the hook fired %d times on a run that recovered nothing, want 2", fired)
	}
}

// pkgOf is the package clause of a Go source file: the first line that is neither blank
// nor a comment. Anything else is not a package clause and yields "".
func pkgOf(src string) string {
	for _, line := range strings.Split(src, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "//") {
			continue
		}
		rest, _ := strings.CutPrefix(trimmed, "package ")
		return strings.TrimSpace(rest)
	}
	return ""
}

// Migration 002 dropped the one-approval-per-permission index because SQLite cannot
// express "at most one non-terminal command" over immutable append-only rows, and the
// invariant moved here: Service.Approve refuses a second live approval under Service.mu.
// A transition row appended anywhere else can break that without touching the schema, so
// the rule is checked instead of trusted — only package commands may append one.
//
// This is a guard against a future regression, NOT a proof that the current code is the
// only possible writer. It sees a file that names the type and calls the store's append;
// a writer that assembled the type from pieces, or reached SQLite without Store.Append,
// would slip past. `_test.go` files are skipped: fixtures legitimately write rows.
func TestOnlyCommandsAppendsTransitions(t *testing.T) {
	// Concatenated, as in web/src/noInnerHtml.test.ts, so this file cannot match itself.
	typ, call := "command."+"transitioned", ".Append("
	root := filepath.Join("..", "..")
	allowed, hits := 0, []string{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(d.Name(), ".go") || strings.HasSuffix(d.Name(), "_test.go") {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		src := string(b)
		if !strings.Contains(src, typ) || !strings.Contains(src, call) {
			return nil
		}
		if pkgOf(src) == "commands" {
			allowed++
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		hits = append(hits, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// Without a known writer the scan found, this guard could be passing on nothing.
	if allowed == 0 {
		t.Fatalf("no transition writer found under %s: the scan root is wrong, so this proves nothing", root)
	}
	if len(hits) != 0 {
		t.Fatalf("only package commands may append a transition row, but these files can (route it through Service, which holds mu):\n  %s",
			strings.Join(hits, "\n  "))
	}
}

// A failing truth query leaves every stranded command untouched and hands the error
// back, so the caller logs it and serves instead of aborting.
func TestRecoveryTruthQueryErrorLeavesNothing(t *testing.T) {
	boom := errors.New("truth endpoint 500")
	for _, tc := range []struct {
		name    string
		prepare func(*fake.Fake)
	}{
		{"unresolved list fails", func(f *fake.Fake) { f.UnresolvedPermissionsErr = boom }},
		{"session status fails", func(f *fake.Fake) { f.SessionStatusMapErr = boom }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := fake.New()
			tc.prepare(f)
			svc, st := newService(t, f)
			id := crashThrough(t, svc, f, "p1", Requested, Accepted, Dispatched)
			f.ResolveExternally("p1")
			idleAt(f, "s1")
			before := types(t, st)
			woken := st.Changed()
			if err := svc.RunRecovery(ctx); !errors.Is(err, boom) {
				t.Fatalf("RunRecovery = %v, want the truth-query error", err)
			}
			if got := types(t, st); !reflect.DeepEqual(got, before) {
				t.Fatalf("a failed truth query wrote rows:\n got %v\nwant %v", got, before)
			}
			if state, _ := st.LatestState(ctx, id); state != string(Dispatched) {
				t.Fatalf("the command is %s, want the untouched DISPATCHED", state)
			}
			if isClosed(woken) {
				t.Fatal("a failed truth query committed something")
			}
		})
	}
}

// A truth query that outruns RecoveryTimeout degrades the same way. The two seconds the
// fake spends are only paid by a build that ignores the timeout.
func TestRecoveryTruthQueryTimeoutLeavesNothing(t *testing.T) {
	f := fake.New()
	svc, st := newService(t, slowTruth{slow{f, 2 * time.Second}})
	svc.RecoveryTimeout = 30 * time.Millisecond
	id := crashThrough(t, svc, f, "p1", Requested, Accepted, Dispatched)
	before := types(t, st)
	woken := st.Changed()
	if err := svc.RunRecovery(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("RunRecovery = %v, want the recovery deadline", err)
	}
	if got := types(t, st); !reflect.DeepEqual(got, before) {
		t.Fatalf("a timed-out truth query wrote rows:\n got %v\nwant %v", got, before)
	}
	if state, _ := st.LatestState(ctx, id); state != string(Dispatched) {
		t.Fatalf("the command is %s, want the untouched DISPATCHED", state)
	}
	if isClosed(woken) {
		t.Fatal("a timed-out truth query committed something")
	}
}

// --- approval exclusivity (the invariant migration 002 removed) --------------

// A second approval of a live permission is REJECTED already_resolved and never reaches
// the provider: the unique index that used to decide this race is gone.
func TestApproveRejectsSecondApprovalOfALivePermission(t *testing.T) {
	f := fake.New()
	svc, st := newService(t, f)
	first := ackCommand(t, svc, f) // ACKNOWLEDGED: still live
	second, err := svc.Approve(ctx, "p1", provider.Once)
	if err != nil {
		t.Fatal(err)
	}
	if second == first {
		t.Fatal("the rejected command reused the live command's id")
	}
	wantTrail(t, st, second, Requested, Rejected)
	if p := latestPayload(t, st, second); p.Reason != "already_resolved" {
		t.Fatalf("reason %q, want already_resolved", p.Reason)
	}
	if len(f.Calls) != 1 {
		t.Fatalf("provider calls %+v, want only the reply the winner made", f.Calls)
	}
}

// Two approvals released together must yield exactly one winner and one REJECTED
// already_resolved, with exactly one reply at the provider. The assertion is
// order-independent, so it needs no sleeps: mu decides which goroutine wins, not luck.
func TestConcurrentApprovalsYieldOneWinner(t *testing.T) {
	const rounds = 8
	for round := range rounds {
		f := fake.New()
		var reached atomic.Int32 // every ReplyPermission entry, refused ones included
		svc, st := newService(t, probe{Fake: f, onReply: func() { reached.Add(1) }})
		if err := svc.Ingest(ctx, provider.Event{Type: provider.PermissionAsked, SessionID: "s1", PermissionID: "p1"}); err != nil {
			t.Fatal(err)
		}
		var ready, done sync.WaitGroup
		ready.Add(2)
		done.Add(2)
		start := make(chan struct{})
		ids, errs := make([]string, 2), make([]error, 2)
		for i := range ids {
			go func() {
				defer done.Done()
				ready.Done() // not deferred: the barrier must open before Approve
				<-start
				ids[i], errs[i] = svc.Approve(ctx, "p1", provider.Once)
			}()
		}
		ready.Wait()
		close(start) // both goroutines leave for Approve at the same instant
		done.Wait()
		if errs[0] != nil || errs[1] != nil {
			t.Fatalf("round %d: Approve errors %v", round, errs)
		}
		if ids[0] == ids[1] {
			t.Fatalf("round %d: both approvals returned command id %s", round, ids[0])
		}
		var winners, losers []string
		for _, id := range ids {
			switch g := cmdTrail(t, st, id); {
			case reflect.DeepEqual(g, []string{"REQUESTED", "ACCEPTED", "DISPATCHED", "ACKNOWLEDGED"}):
				winners = append(winners, id)
			case reflect.DeepEqual(g, []string{"REQUESTED", "REJECTED"}):
				losers = append(losers, id)
			default:
				t.Fatalf("round %d: command %s trail %v, want a full approval or a REQUESTED-then-REJECTED one", round, id, g)
			}
		}
		if len(winners) != 1 || len(losers) != 1 {
			t.Fatalf("round %d: %d winners %v and %d losers %v, want one each", round, len(winners), winners, len(losers), ids)
		}
		if p := latestPayload(t, st, losers[0]); p.Reason != "already_resolved" {
			t.Fatalf("round %d: loser reason %q, want already_resolved", round, p.Reason)
		}
		if n := reached.Load(); n != 1 {
			t.Fatalf("round %d: the provider saw %d replies, want exactly 1", round, n)
		}
	}
}

// A FAILED newest command with no recorded reply leaves the permission approvable: a
// new command runs past ACCEPTED to the provider, exactly once, and the one after it
// loses.
func TestApproveRetriesAfterFailed(t *testing.T) {
	f := fake.New()
	svc, st := newService(t, f)
	crashThrough(t, svc, f, "p1", Requested, Accepted, Dispatched, Failed)
	if _, ok, _ := st.FindByPermission(ctx, "provider.permission.replied", "p1"); ok {
		t.Fatal("the fixture recorded a reply; the scenario is about its absence")
	}
	id, err := svc.Approve(ctx, "p1", provider.Once)
	if err != nil {
		t.Fatal(err)
	}
	wantTrail(t, st, id, Requested, Accepted, Dispatched, Acknowledged)
	if len(f.Calls) != 1 {
		t.Fatalf("provider calls %+v, want exactly one reply", f.Calls)
	}
	second, err := svc.Approve(ctx, "p1", provider.Once)
	if err != nil {
		t.Fatal(err)
	}
	wantTrail(t, st, second, Requested, Rejected)
	if len(f.Calls) != 1 {
		t.Fatalf("the retry after the winner reached the provider: %+v", f.Calls)
	}
}

// A FAILED permission is discoverable: it is listed as pending with the failed command's
// state, and approving it again runs a fresh command.
func TestFailedPermissionIsListedThenRetried(t *testing.T) {
	f := fake.New()
	svc, st := newService(t, f)
	crashThrough(t, svc, f, "p1", Requested, Accepted, Dispatched, Failed)
	_, got, err := st.Pending(ctx)
	if err != nil || len(got) != 1 || got[0].PermissionID != "p1" || got[0].CommandState != string(Failed) {
		t.Fatalf("pending %+v err %v, want p1 listed with command FAILED", got, err)
	}
	id, err := svc.Approve(ctx, "p1", provider.Once)
	if err != nil {
		t.Fatal(err)
	}
	if _, got, _ = st.Pending(ctx); len(got) != 1 || got[0].CommandID != id {
		t.Fatalf("pending %+v, want p1 now carrying the retry command %s", got, id)
	}
}

// A CANCELLED newest command whose provider call never landed does not block a retry.
func TestApproveRetriesAfterCancelled(t *testing.T) {
	f := fake.New()
	svc, st := newService(t, f)
	crashThrough(t, svc, f, "p2", Requested, Accepted, Dispatched, Cancelled)
	id, err := svc.Approve(ctx, "p2", provider.Reject)
	if err != nil {
		t.Fatal(err)
	}
	wantTrail(t, st, id, Requested, Accepted, Dispatched, Acknowledged)
	if len(f.Calls) != 1 {
		t.Fatalf("provider calls %+v, want exactly one reply", f.Calls)
	}
}

// SUCCEEDED is never retryable, even with no recorded reply: a recovery-bridged crash
// must not leave the permission approvable again.
func TestApproveNeverRetriesSucceeded(t *testing.T) {
	f := fake.New()
	var reached atomic.Int32
	svc, st := newService(t, probe{Fake: f, onReply: func() { reached.Add(1) }})
	crashThrough(t, svc, f, "p3", Requested, Accepted, Dispatched, Acknowledged, Executing, Succeeded)
	id, err := svc.Approve(ctx, "p3", provider.Once)
	if err != nil {
		t.Fatal(err)
	}
	wantTrail(t, st, id, Requested, Rejected)
	if p := latestPayload(t, st, id); p.Reason != "already_resolved" {
		t.Fatalf("reason %q, want already_resolved", p.Reason)
	}
	if n := reached.Load(); n != 0 {
		t.Fatalf("the provider saw %d replies, want none", n)
	}
}

// Abort writes CANCELLED and node.abort in one transaction: a fault between them leaves
// neither row and no provider call, and a clean run adds exactly those two rows, adjacent.
// Changed() cannot show a second commit (both land before it is read), so the fault
// subtest is what pins "one commit".
func TestAbortIsAtomic(t *testing.T) {
	t.Run("a fault between the two writes leaves neither", func(t *testing.T) {
		f := fake.New()
		svc, st := newService(t, f)
		id := ackCommand(t, svc, f)
		before, calls := types(t, st), len(f.Calls)
		woken := st.Changed()
		boom := errors.New("fault between CANCELLED and node.abort")
		svc.injectFault = func() error { return boom }
		if err := svc.Abort(ctx, "s1"); !errors.Is(err, boom) {
			t.Fatalf("Abort = %v, want the injected fault", err)
		}
		if got := types(t, st); !reflect.DeepEqual(got, before) {
			t.Fatalf("a faulted Abort left rows behind:\n got %v\nwant %v", got, before)
		}
		if state, _ := st.LatestState(ctx, id); state != string(Acknowledged) {
			t.Fatalf("command is %s, want the untouched ACKNOWLEDGED", state)
		}
		if len(f.Calls) != calls {
			t.Fatalf("provider called after a failed write: %+v", f.Calls)
		}
		if isClosed(woken) {
			t.Fatal("the rolled-back Abort woke a Changed waiter")
		}
	})
	t.Run("a clean run adds exactly two adjacent rows", func(t *testing.T) {
		f := fake.New()
		svc, st := newService(t, f)
		ackCommand(t, svc, f)
		head, err := st.Head(ctx)
		if err != nil {
			t.Fatal(err)
		}
		woken := st.Changed()
		if err := svc.Abort(ctx, "s1"); err != nil {
			t.Fatal(err)
		}
		evs, _ := st.ReadN(ctx, head, 10)
		if len(evs) != 2 || evs[0].Type != "command.transitioned" || evs[1].Type != "node.abort" || evs[1].Seq != evs[0].Seq+1 {
			t.Fatalf("Abort appended %+v, want CANCELLED then node.abort, adjacent", evs)
		}
		if !isClosed(woken) {
			t.Fatal("the Abort transaction never woke Changed")
		}
	})
}

// --- multi-open routing (p1-hardening C1) ------------------------------------

var (
	toAck  = []State{Requested, Accepted, Dispatched, Acknowledged}
	toExec = []State{Requested, Accepted, Dispatched, Acknowledged, Executing}
)

// seedCmd leaves a command "cmd-<pid>" of session sid at the end of chain, as crashThrough
// does for s1 only, and returns its id.
func seedCmd(t *testing.T, svc *Service, sid, pid string, chain ...State) string {
	t.Helper()
	if err := svc.Ingest(ctx, provider.Event{Type: provider.PermissionAsked, SessionID: sid, PermissionID: pid}); err != nil {
		t.Fatal(err)
	}
	id := "cmd-" + pid
	c := &cmd{payload{CommandID: id, Kind: kind, PermissionID: pid, Reply: provider.Once}, sid}
	for _, to := range chain {
		if err := svc.step(ctx, nil, c, to, nil); err != nil {
			t.Fatal(err)
		}
	}
	return id
}

// ingestDelta ingests ev and returns every row it made visible, requiring a Changed channel
// taken beforehand to be closed after. It cannot count commits (fire swaps the channel): the
// whole delta is the witness.
func ingestDelta(t *testing.T, svc *Service, st *events.Store, ev provider.Event) []string {
	t.Helper()
	head, err := st.Head(ctx)
	if err != nil {
		t.Fatal(err)
	}
	woken := st.Changed()
	if err := svc.Ingest(ctx, ev); err != nil {
		t.Fatal(err)
	}
	if !isClosed(woken) {
		t.Fatal("Ingest did not wake Changed")
	}
	return delta(t, st, head)
}

func wantRows(t *testing.T, got []string, want ...string) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("rows this call made visible:\n got %v\nwant %v", got, want)
	}
}

func wantState(t *testing.T, st *events.Store, id string, want State) {
	t.Helper()
	if got, _ := st.LatestState(ctx, id); got != string(want) {
		t.Fatalf("command %s is %s, want %s", id, got, want)
	}
}

func repeat(n int, row string) (out []string) {
	for range n {
		out = append(out, row)
	}
	return out
}

// idle moves every ACKNOWLEDGED or EXECUTING command of the session, in one commit, and a
// command of another session is left alone.
func TestIngestIdleCompletesAllOpen(t *testing.T) {
	svc, st := newService(t, fake.New())
	cA := seedCmd(t, svc, "s1", "pA", toExec...)
	cB := seedCmd(t, svc, "s1", "pB", toAck...)
	cC := seedCmd(t, svc, "s2", "pC", toExec...)
	wantRows(t, ingestDelta(t, svc, st, statusEvent("s1", "idle")),
		"provider.session.status", "command.transitioned:SUCCEEDED",
		"command.transitioned:EXECUTING", "command.transitioned:SUCCEEDED")
	wantState(t, st, cA, Succeeded)
	wantState(t, st, cB, Succeeded)
	wantState(t, st, cC, Executing)
}

// session.error fails every open command with a legal edge, a stranded DISPATCHED one
// included.
func TestIngestErrorFailsAllOpen(t *testing.T) {
	svc, st := newService(t, fake.New())
	cA := seedCmd(t, svc, "s1", "pA", toAck...)
	cB := seedCmd(t, svc, "s1", "pB", Requested, Accepted, Dispatched)
	wantRows(t, ingestDelta(t, svc, st, provider.Event{Type: provider.SessionError, SessionID: "s1",
		Raw: []byte(`{"error":{"data":{"message":"boom"}}}`)}),
		"provider.session.error", "command.transitioned:FAILED", "command.transitioned:FAILED")
	for _, id := range []string{cA, cB} {
		wantState(t, st, id, Failed)
		if p := latestPayload(t, st, id); p.ErrorCode == "" || p.ErrorMessage != "boom" {
			t.Fatalf("command %s error %q/%q, want a code and the provider message", id, p.ErrorCode, p.ErrorMessage)
		}
	}
}

// session.error skips an open command with no legal edge to FAILED (REQUESTED, ACCEPTED)
// instead of failing the whole Ingest: the legal command still fails and the provider
// row is still written, all in one commit and one Changed wake.
func TestIngestErrorSkipsCommandsWithoutFailedEdge(t *testing.T) {
	errEv := provider.Event{Type: provider.SessionError, SessionID: "s1",
		Raw: []byte(`{"error":{"data":{"message":"boom"}}}`)}
	for _, tc := range []struct {
		name   string
		chain  []State
		legalA bool // seed the EXECUTING command first
	}{
		{"accepted older", []State{Requested, Accepted}, false},
		{"accepted newer", []State{Requested, Accepted}, true},
		{"requested older", []State{Requested}, false},
		{"requested newer", []State{Requested}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, st := newService(t, fake.New())
			var legal, stuck string
			if tc.legalA {
				legal = seedCmd(t, svc, "s1", "pL", toExec...)
				stuck = seedCmd(t, svc, "s1", "pS", tc.chain...)
			} else {
				stuck = seedCmd(t, svc, "s1", "pS", tc.chain...)
				legal = seedCmd(t, svc, "s1", "pL", toExec...)
			}
			before := latestPayload(t, st, stuck)
			wantRows(t, ingestDelta(t, svc, st, errEv), "provider.session.error", "command.transitioned:FAILED")
			wantState(t, st, legal, Failed)
			if got := latestPayload(t, st, stuck); got != before {
				t.Fatalf("the skipped command changed: %+v, was %+v", got, before)
			}
			wantState(t, st, stuck, tc.chain[len(tc.chain)-1])
		})
	}
}

// replied moves only the command that holds its permission id; a foreign one moves nothing.
func TestIngestRepliedMatchesByPermissionID(t *testing.T) {
	svc, st := newService(t, fake.New())
	cA := seedCmd(t, svc, "s1", "pA", toAck...)
	cB := seedCmd(t, svc, "s1", "pB", toAck...)
	replied := func(pid string) provider.Event {
		return provider.Event{Type: provider.PermissionReplied, SessionID: "s1", PermissionID: pid}
	}
	wantRows(t, ingestDelta(t, svc, st, replied("pA")), "provider.permission.replied", "command.transitioned:EXECUTING")
	wantState(t, st, cA, Executing)
	wantState(t, st, cB, Acknowledged)
	wantRows(t, ingestDelta(t, svc, st, replied("pB")), "provider.permission.replied", "command.transitioned:EXECUTING")
	wantState(t, st, cB, Executing)
	wantRows(t, ingestDelta(t, svc, st, replied("per_2")), "provider.permission.replied")
}

// busy moves every ACKNOWLEDGED command to EXECUTING.
func TestIngestBusyMovesEveryAcknowledged(t *testing.T) {
	svc, st := newService(t, fake.New())
	cA := seedCmd(t, svc, "s1", "pA", toAck...)
	cB := seedCmd(t, svc, "s1", "pB", toAck...)
	wantRows(t, ingestDelta(t, svc, st, statusEvent("s1", "busy")),
		"provider.session.status", "command.transitioned:EXECUTING", "command.transitioned:EXECUTING")
	wantState(t, st, cA, Executing)
	wantState(t, st, cB, Executing)
}

// With no open command the provider event is still committed (once, waking Changed) and no
// command moves; a repeated idle after SUCCEEDED changes none either.
func TestIngestZeroOpenCommands(t *testing.T) {
	svc, st := newService(t, fake.New())
	wantRows(t, ingestDelta(t, svc, st, statusEvent("s1", "idle")), "provider.session.status")
	id := seedCmd(t, svc, "s1", "pA", toExec...)
	wantRows(t, ingestDelta(t, svc, st, statusEvent("s1", "idle")), "provider.session.status", "command.transitioned:SUCCEEDED")
	wantRows(t, ingestDelta(t, svc, st, statusEvent("s1", "idle")), "provider.session.status")
	wantState(t, st, id, Succeeded)
}

// The same session event repeated over 0, 1 and 2 open commands: the first moves each
// command, the repeat only records itself.
func TestIngestRepeatedSessionEvents(t *testing.T) {
	for n := range 3 {
		t.Run(fmt.Sprintf("%d open", n), func(t *testing.T) {
			svc, st := newService(t, fake.New())
			for i := range n {
				seedCmd(t, svc, "s1", fmt.Sprintf("p%d", i), toAck...)
			}
			status := "provider.session.status"
			wantRows(t, ingestDelta(t, svc, st, statusEvent("s1", "busy")),
				append([]string{status}, repeat(n, "command.transitioned:EXECUTING")...)...)
			wantRows(t, ingestDelta(t, svc, st, statusEvent("s1", "busy")), status)
			wantRows(t, ingestDelta(t, svc, st, statusEvent("s1", "idle")),
				append([]string{status}, repeat(n, "command.transitioned:SUCCEEDED")...)...)
			wantRows(t, ingestDelta(t, svc, st, statusEvent("s1", "idle")), status)
		})
	}
}

// A fault on the SECOND command's advance, after the first command's transition was
// appended, rolls back the provider event and the first command too.
func TestIngestFaultOnSecondCommandRollsBack(t *testing.T) {
	svc, st := newService(t, fake.New())
	cA := seedCmd(t, svc, "s1", "pA", toAck...)
	cB := seedCmd(t, svc, "s1", "pB", toAck...)
	before := types(t, st)
	woken := st.Changed()
	boom := errors.New("fault on the second command")
	calls := 0
	svc.injectFault = func() error {
		if calls++; calls == 2 {
			return boom
		}
		return nil
	}
	if err := svc.Ingest(ctx, statusEvent("s1", "idle")); !errors.Is(err, boom) {
		t.Fatalf("Ingest = %v, want the injected fault", err)
	}
	if calls != 2 {
		t.Fatalf("advance ran %d times, want the fault on the 2nd", calls)
	}
	if got := types(t, st); !reflect.DeepEqual(got, before) {
		t.Fatalf("rows from the failed Ingest are visible:\n got %v\nwant %v", got, before)
	}
	wantState(t, st, cA, Acknowledged)
	wantState(t, st, cB, Acknowledged)
	if isClosed(woken) {
		t.Fatal("the rolled-back Ingest woke a Changed waiter")
	}
}

// Abort cancels every open command and records node.abort in one commit; the provider is
// called once, only after that commit.
func TestAbortCancelsAllOpen(t *testing.T) {
	var st *events.Store
	var head int64
	var atAbort []string
	aborts := 0
	svc, st := newService(t, abortProbe{Fake: fake.New(), onAbort: func() { aborts++; atAbort = delta(t, st, head) }})
	cA := seedCmd(t, svc, "s1", "pA", toExec...)
	cB := seedCmd(t, svc, "s1", "pB", toAck...)
	head, _ = st.Head(ctx)
	woken := st.Changed()
	if err := svc.Abort(ctx, "s1"); err != nil {
		t.Fatal(err)
	}
	want := []string{"command.transitioned:CANCELLED", "command.transitioned:CANCELLED", "node.abort"}
	wantRows(t, atAbort, want...)
	wantRows(t, delta(t, st, head), want...)
	if aborts != 1 || !isClosed(woken) {
		t.Fatalf("provider Abort called %d times (want 1), Changed woken %v", aborts, isClosed(woken))
	}
	for _, id := range []string{cA, cB} {
		wantState(t, st, id, Cancelled)
		if p := latestPayload(t, st, id); p.Reason != "aborted" {
			t.Fatalf("command %s reason %q, want aborted", id, p.Reason)
		}
	}
}

// A fault after both CANCELLED writes leaves neither of them, no node.abort, and no
// provider call.
func TestAbortFaultTwoCommandsRollsBack(t *testing.T) {
	f := fake.New()
	svc, st := newService(t, f)
	cA := seedCmd(t, svc, "s1", "pA", toExec...)
	cB := seedCmd(t, svc, "s1", "pB", toAck...)
	before, calls := types(t, st), len(f.Calls)
	woken := st.Changed()
	boom := errors.New("fault after both cancellations")
	svc.injectFault = func() error { return boom }
	if err := svc.Abort(ctx, "s1"); !errors.Is(err, boom) {
		t.Fatalf("Abort = %v, want the injected fault", err)
	}
	if got := types(t, st); !reflect.DeepEqual(got, before) {
		t.Fatalf("a faulted Abort left rows behind:\n got %v\nwant %v", got, before)
	}
	wantState(t, st, cA, Executing)
	wantState(t, st, cB, Acknowledged)
	if len(f.Calls) != calls || isClosed(woken) {
		t.Fatalf("provider called (%+v) or Changed woken after a failed Abort", f.Calls)
	}
}

// --- pinned provider deadlines (p1-hardening C2a) ---------------------------
//
// deadlines records, per provider method, how much of its context deadline was left when
// the call started. A fresh WithTimeout started just before the call leaves a hair under
// the full budget, so the assertions are windows, never sleeps. A call made without a
// deadline records a huge value that fails every window.
type deadlines struct {
	*fake.Fake
	left map[string]time.Duration
}

func newDeadlines() *deadlines { return &deadlines{fake.New(), map[string]time.Duration{}} }

func (d *deadlines) rec(name string, c context.Context) {
	left := time.Duration(1 << 62)
	if dl, ok := c.Deadline(); ok {
		left = time.Until(dl)
	}
	d.left[name] = left
}

func (d *deadlines) SendPrompt(c context.Context, sid, text string) error {
	d.rec("SendPrompt", c)
	return d.Fake.SendPrompt(c, sid, text)
}
func (d *deadlines) ReplyPermission(c context.Context, sid, pid string, r provider.Reply) error {
	d.rec("ReplyPermission", c)
	return d.Fake.ReplyPermission(c, sid, pid, r)
}
func (d *deadlines) Abort(c context.Context, sid string) error {
	d.rec("Abort", c)
	return d.Fake.Abort(c, sid)
}
func (d *deadlines) UnresolvedPermissions(c context.Context) ([]string, error) {
	d.rec("UnresolvedPermissions", c)
	return d.Fake.UnresolvedPermissions(c)
}
func (d *deadlines) SessionStatusMap(c context.Context) (map[string]string, error) {
	d.rec("SessionStatusMap", c)
	return d.Fake.SessionStatusMap(c)
}

// wantWindow asserts the named call ran and had (lo, hi] left of its deadline.
func (d *deadlines) wantWindow(t *testing.T, name string, lo, hi time.Duration) {
	t.Helper()
	left, ok := d.left[name]
	if !ok {
		t.Errorf("%s was never called", name)
		return
	}
	if left <= lo || left > hi {
		t.Errorf("%s had %v of deadline left, want in (%v, %v]", name, left, lo, hi)
	}
}

func TestProviderCallDeadlines(t *testing.T) {
	d := newDeadlines()
	svc, _ := newService(t, d) // default config: nothing overrides ProviderTimeout
	if err := svc.Prompt(ctx, "s1", "hi"); err != nil {
		t.Fatal(err)
	}
	if err := svc.Ingest(ctx, provider.Event{Type: provider.PermissionAsked, SessionID: "s1", PermissionID: "p1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Approve(ctx, "p1", provider.Once); err != nil {
		t.Fatal(err)
	}
	if err := svc.Abort(ctx, "s1"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"SendPrompt", "ReplyPermission", "Abort"} {
		d.wantWindow(t, name, 29*time.Second, 30*time.Second)
	}
}

func TestRecoveryTruthQueryDeadlines(t *testing.T) {
	d := newDeadlines()
	svc, _ := newService(t, d)
	crashThrough(t, svc, d.Fake, "p1", Requested, Accepted, Dispatched)
	if err := svc.RunRecovery(ctx); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"UnresolvedPermissions", "SessionStatusMap"} {
		d.wantWindow(t, name, 9*time.Second, 10*time.Second) // RecoveryTimeout, not ProviderTimeout
	}
}
