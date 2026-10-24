package commands

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"tsukuru/node/internal/events"
	"tsukuru/node/internal/provider"
	"tsukuru/node/internal/provider/fake"
)

// nonDurable makes f report that its pending permissions do not survive a Node restart.
func nonDurable(f *fake.Fake) {
	c := f.Capabilities()
	c.PermissionsDurable = false
	f.SetCapabilities(c)
}

// countingTruth counts the truth queries a recovery makes.
type countingTruth struct {
	*fake.Fake
	unresolved, status, errs atomic.Int32
}

func (c *countingTruth) UnresolvedPermissions(ctx context.Context) ([]string, error) {
	c.unresolved.Add(1)
	return c.Fake.UnresolvedPermissions(ctx)
}

func (c *countingTruth) SessionStatusMap(ctx context.Context) (map[string]string, error) {
	c.status.Add(1)
	return c.Fake.SessionStatusMap(ctx)
}

func (c *countingTruth) SessionErrors(ctx context.Context, sids []string) (map[string]json.RawMessage, error) {
	c.errs.Add(1)
	return c.Fake.SessionErrors(ctx, sids)
}

func newestSeq(t *testing.T, st *events.Store, id string) int64 {
	t.Helper()
	e, ok, err := st.Latest(ctx, id)
	if err != nil || !ok {
		t.Fatalf("Latest(%s) ok=%v err=%v", id, ok, err)
	}
	return e.Seq
}

const interruptedMsg = "the agent process ended when the Node stopped; the request is gone"

func wantInterrupted(t *testing.T, st *events.Store, id string, cause int64) {
	t.Helper()
	e, _, _ := st.Latest(ctx, id)
	p := latestPayload(t, st, id)
	if p.State != Failed || p.ErrorCode != "recovery_interrupted" || p.ErrorMessage != interruptedMsg {
		t.Fatalf("command %s newest payload %+v, want FAILED recovery_interrupted with the fixed text", id, p)
	}
	if e.CausationID != cause {
		t.Fatalf("command %s cites row %d, want its newest row %d", id, e.CausationID, cause)
	}
}

func TestRecoveryNonDurableDispatchedFails(t *testing.T) {
	f := fake.New()
	nonDurable(f)
	svc, st := newService(t, f)
	id := crashThrough(t, svc, f, "p1", Requested, Accepted, Dispatched)
	cause := newestSeq(t, st, id)
	head, _ := st.Head(ctx)
	if err := svc.RunRecovery(ctx); err != nil {
		t.Fatal(err)
	}
	wantTrail(t, st, id, Requested, Accepted, Dispatched, Failed)
	wantInterrupted(t, st, id, cause)
	if evs, _ := st.ReadN(ctx, head, 10); len(evs) != 1 {
		t.Fatalf("recovery appended %d rows, want exactly one transaction row", len(evs))
	}
}

func TestRecoveryNonDurableAcknowledgedAndExecutingFail(t *testing.T) {
	for _, tc := range []struct {
		name  string
		chain []State
	}{
		{"acknowledged", []State{Requested, Accepted, Dispatched, Acknowledged}},
		{"executing", []State{Requested, Accepted, Dispatched, Acknowledged, Executing}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := fake.New()
			nonDurable(f)
			svc, st := newService(t, f)
			id := crashThrough(t, svc, f, "p1", tc.chain...)
			cause := newestSeq(t, st, id)
			head, _ := st.Head(ctx)
			if err := svc.RunRecovery(ctx); err != nil {
				t.Fatal(err)
			}
			wantTrail(t, st, id, append(tc.chain, Failed)...)
			wantInterrupted(t, st, id, cause)
			if evs, _ := st.ReadN(ctx, head, 10); len(evs) != 1 {
				t.Fatalf("recovery appended %d rows, want one", len(evs))
			}
		})
	}
}

func TestRecoveryNonDurableLeavesRequestedAndAccepted(t *testing.T) {
	f := fake.New()
	nonDurable(f)
	svc, st := newService(t, f)
	req := crashThrough(t, svc, f, "p-req", Requested)
	acc := crashThrough(t, svc, f, "p-acc", Requested, Accepted)
	head, _ := st.Head(ctx)
	if err := svc.RunRecovery(ctx); err != nil {
		t.Fatal(err)
	}
	if evs, _ := st.ReadN(ctx, head, 10); len(evs) != 0 {
		t.Fatalf("recovery appended %d rows for REQUESTED/ACCEPTED commands, want none", len(evs))
	}
	wantTrail(t, st, req, Requested)
	wantTrail(t, st, acc, Requested, Accepted)
}

func TestRecoveryNonDurableMakesNoProviderQueries(t *testing.T) {
	boom := errors.New("must not be asked")
	f := fake.New()
	nonDurable(f)
	f.UnresolvedPermissionsErr, f.SessionStatusMapErr, f.SessionErrorsErr = boom, boom, boom
	p := &countingTruth{Fake: f}
	svc, st := newService(t, p)
	ids := []string{
		crashThrough(t, svc, f, "p1", Requested, Accepted, Dispatched),
		crashThrough(t, svc, f, "p2", Requested, Accepted, Dispatched, Acknowledged),
	}
	if err := svc.RunRecovery(ctx); err != nil {
		t.Fatalf("RunRecovery = %v, want nil: no truth query may be made", err)
	}
	if u, s, e := p.unresolved.Load(), p.status.Load(), p.errs.Load(); u+s+e != 0 {
		t.Fatalf("truth queries made: unresolved=%d status=%d errors=%d, want 0", u, s, e)
	}
	for _, id := range ids {
		if state, _ := st.LatestState(ctx, id); state != string(Failed) {
			t.Fatalf("command %s is %s, want FAILED", id, state)
		}
	}
}

func TestRecoveryNonDurableSendsNoReply(t *testing.T) {
	f := fake.New()
	nonDurable(f)
	svc, _ := newService(t, f)
	crashThrough(t, svc, f, "p1", Requested, Accepted, Dispatched)
	crashThrough(t, svc, f, "p2", Requested, Accepted, Dispatched, Acknowledged)
	if err := svc.RunRecovery(ctx); err != nil {
		t.Fatal(err)
	}
	for _, c := range f.Calls {
		if c.Method == "ReplyPermission" {
			t.Fatalf("recovery called the provider: %+v", c)
		}
	}
}

func TestRecoveryNonDurableIdempotent(t *testing.T) {
	f := fake.New()
	nonDurable(f)
	svc, st := newService(t, f)
	crashThrough(t, svc, f, "p1", Requested, Accepted, Dispatched)
	crashThrough(t, svc, f, "p2", Requested, Accepted, Dispatched, Acknowledged, Executing)
	crashThrough(t, svc, f, "p3", Requested, Accepted)
	if err := svc.RunRecovery(ctx); err != nil {
		t.Fatal(err)
	}
	before := types(t, st)
	for range 3 {
		if err := svc.RunRecovery(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if got := types(t, st); !reflect.DeepEqual(got, before) {
		t.Fatalf("re-runs appended %v, want %v", got, before)
	}
}

func TestRecoveryNonDurableHookBetweenCommands(t *testing.T) {
	f := fake.New()
	nonDurable(f)
	svc, st := newService(t, f)
	a := crashThrough(t, svc, f, "p1", Requested, Accepted, Dispatched)
	b := crashThrough(t, svc, f, "p2", Requested, Accepted, Dispatched, Acknowledged)
	var seen []string
	svc.afterRecoveryCommit = func() {
		// Each command is its own transaction: when the hook fires, the earlier command is
		// durable and the later one is not yet touched.
		sa, _ := st.LatestState(ctx, a)
		sb, _ := st.LatestState(ctx, b)
		seen = append(seen, sa+"/"+sb)
	}
	if err := svc.RunRecovery(ctx); err != nil {
		t.Fatal(err)
	}
	if want := []string{"FAILED/ACKNOWLEDGED", "FAILED/FAILED"}; !reflect.DeepEqual(seen, want) {
		t.Fatalf("hook saw %v, want %v", seen, want)
	}
}

// A durable provider keeps the truth-query path: the same stranded ACKNOWLEDGED command is
// not failed, and the queries are made.
func TestRecoveryDurableStillQueriesAndKeepsAcknowledged(t *testing.T) {
	f := fake.New()
	p := &countingTruth{Fake: f}
	svc, st := newService(t, p)
	id := crashThrough(t, svc, f, "p1", Requested, Accepted, Dispatched, Acknowledged)
	crashThrough(t, svc, f, "p2", Requested, Accepted, Dispatched)
	f.ResolveExternally("p2")
	if err := svc.RunRecovery(ctx); err != nil {
		t.Fatal(err)
	}
	if p.unresolved.Load() == 0 || p.status.Load() == 0 {
		t.Fatal("a durable provider must still be asked for the truth")
	}
	wantTrail(t, st, id, Requested, Accepted, Dispatched, Acknowledged)
}

// One undecodable open row must not strand the commands after it: they still end FAILED and
// the run returns an error (the loop collects errors and joins them, it does not stop).
func TestRecoveryNonDurableContinuesPastABadRow(t *testing.T) {
	f := fake.New()
	nonDurable(f)
	// Built by hand: newService's audit would (rightly) flag the deliberately bad row.
	st, err := events.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	svc := New(st, f, func() time.Time { return time.Unix(0, 0) })
	a := crashThrough(t, svc, f, "p1", Requested, Accepted, Dispatched)
	// Valid JSON (the open-commands query reads its state) that does not decode as a payload.
	if _, err := st.Append(ctx, nil, events.Event{TS: "1970-01-01T00:00:00Z", Type: transitioned,
		SessionID: "s1", CorrelationID: "cmd-bad", Payload: []byte(`{"command_id":7,"state":"DISPATCHED"}`)}); err != nil {
		t.Fatal(err)
	}
	b := crashThrough(t, svc, f, "p2", Requested, Accepted, Dispatched, Acknowledged)
	if err := svc.RunRecovery(ctx); err == nil {
		t.Fatal("RunRecovery = nil, want the decode error of the bad row")
	}
	for _, id := range []string{a, b} {
		if state, _ := st.LatestState(ctx, id); state != string(Failed) {
			t.Fatalf("command %s is %s, want FAILED despite the bad row", id, state)
		}
	}
}

// The FAILED row carries the project of the command's own previous row.
func TestRecoveryNonDurableKeepsTheProject(t *testing.T) {
	f := fake.New()
	nonDurable(f)
	svc, st := newService(t, f)
	f.Ask("s1", "p1")
	if err := svc.Ingest(ctx, provider.Event{Type: provider.PermissionAsked, SessionID: "s1",
		PermissionID: "p1", ProjectID: "proj-1"}); err != nil {
		t.Fatal(err)
	}
	c := &cmd{payload: payload{CommandID: "cmd-p1", Kind: kind, PermissionID: "p1", Reply: provider.Once},
		session: "s1", project: "proj-1"}
	stepChain(t, svc, c, "", []State{Requested, Accepted, Dispatched})
	if err := svc.RunRecovery(ctx); err != nil {
		t.Fatal(err)
	}
	e, ok, err := st.Latest(ctx, "cmd-p1")
	if err != nil || !ok {
		t.Fatalf("Latest ok=%v err=%v", ok, err)
	}
	if latestPayload(t, st, "cmd-p1").State != Failed || e.ProjectID != "proj-1" {
		t.Fatalf("newest row state/project = %+v / %q, want FAILED / proj-1", latestPayload(t, st, "cmd-p1"), e.ProjectID)
	}
}
