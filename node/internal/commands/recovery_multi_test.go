package commands

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tsukuru/node/internal/events"
	"tsukuru/node/internal/provider"
	"tsukuru/node/internal/provider/fake"
)

// switchable is a fake whose Connect fails while down is set, so a test decides when the member
// becomes available, and which records the sessions each truth query was asked about.
type switchable struct {
	*fake.Fake
	down atomic.Bool

	mu      sync.Mutex
	queries []string // "unresolved", "status", "errors:<sids>"
}

func (g *switchable) Connect(ctx context.Context) (<-chan provider.Event, error) {
	if g.down.Load() {
		return nil, errors.New("down")
	}
	return g.Fake.Connect(ctx)
}

func (g *switchable) record(q string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.queries = append(g.queries, q)
}

func (g *switchable) asked() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.queries)
}

func (g *switchable) UnresolvedPermissions(ctx context.Context) ([]string, error) {
	g.record("unresolved")
	return g.Fake.UnresolvedPermissions(ctx)
}

func (g *switchable) SessionStatusMap(ctx context.Context) (map[string]string, error) {
	g.record("status")
	return g.Fake.SessionStatusMap(ctx)
}

func (g *switchable) SessionErrors(ctx context.Context, sids []string) (map[string]json.RawMessage, error) {
	b, _ := json.Marshal(sids)
	g.record("errors:" + string(b))
	return g.Fake.SessionErrors(ctx, sids)
}

// multi is a Service over a Router of two members: a (durable) owns session sa, b
// (non-durable) owns sb. The Router's stream is drained, not ingested: the tests drive
// Ingest themselves.
type multi struct {
	r    *provider.Router
	a, b *switchable
	svc  *Service
	st   *events.Store
	up   chan string // the Router's OnAvailable calls

	mu      sync.Mutex
	retries []func()
}

func newMulti(t *testing.T, bDown bool) *multi {
	t.Helper()
	m := &multi{a: &switchable{Fake: fake.New()}, b: &switchable{Fake: fake.New()}, up: make(chan string, 8)}
	nonDurable(m.b.Fake)
	m.b.down.Store(bDown)
	m.r = provider.NewRouter([]provider.Member{{Name: "a", P: m.a}, {Name: "b", P: m.b}}, provider.RouterOptions{
		After: func(_ time.Duration, f func()) provider.Stopper {
			m.mu.Lock()
			defer m.mu.Unlock()
			m.retries = append(m.retries, f)
			return time.NewTimer(time.Hour) // never fires; the test runs f by hand
		},
		OnAvailable: func(name string) { m.up <- name },
	})
	m.r.Seed(map[string]string{"sa": "a", "sb": "b"})
	out, err := m.r.Connect(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		for range out {
		}
		close(done)
	}()
	t.Cleanup(func() { <-done })
	m.svc, m.st = newService(t, m.r)
	return m
}

// retry runs every scheduled reconnect attempt now.
func (m *multi) retry() {
	m.mu.Lock()
	fs := m.retries
	m.retries = nil
	m.mu.Unlock()
	for _, f := range fs {
		f()
	}
}

// strand leaves a command for pid in session sid at the end of chain, its rows carrying
// prov ("" stores NULL, so the owner comes from the session). f, when set, also holds pid.
func (m *multi) strand(t *testing.T, f *switchable, sid, pid, prov string, chain ...State) string {
	t.Helper()
	m.ask(t, f, sid, pid, prov)
	id := "cmd-" + pid
	stepAll(t, m.svc, &cmd{payload: payload{CommandID: id, Kind: kind, PermissionID: pid, Reply: provider.Once},
		session: sid, provider: prov}, chain)
	return id
}

// ask records pid's asked row from prov; f, when set, holds pid as unresolved.
func (m *multi) ask(t *testing.T, f *switchable, sid, pid, prov string) {
	t.Helper()
	if f != nil {
		f.Ask(sid, pid)
	}
	if err := m.svc.Ingest(ctx, provider.Event{Type: provider.PermissionAsked, SessionID: sid, PermissionID: pid, Provider: prov}); err != nil {
		t.Fatal(err)
	}
}

// newestProvider is the provider of the command's newest row.
func newestProvider(t *testing.T, st *events.Store, id string) string {
	t.Helper()
	e, ok, err := st.Latest(ctx, id)
	if err != nil || !ok {
		t.Fatalf("Latest(%s) ok=%v err=%v", id, ok, err)
	}
	return e.Provider
}

func TestRowsCarryProvider(t *testing.T) {
	m := newMulti(t, false)
	m.ask(t, m.b, "sb", "pb", "b")
	id, err := m.svc.Approve(ctx, "pb", provider.Once)
	if err != nil {
		t.Fatal(err)
	}
	wantTrail(t, m.st, id, Requested, Accepted, Dispatched, Acknowledged)
	if err := m.svc.Ingest(ctx, provider.Event{Type: provider.SessionStatus, SessionID: "sb", Provider: "b",
		Raw: []byte(`{"status":{"type":"idle"}}`)}); err != nil {
		t.Fatal(err)
	}
	wantTrail(t, m.st, id, Requested, Accepted, Dispatched, Acknowledged, Executing, Succeeded)
	if err := m.svc.Prompt(ctx, "sb", "go on"); err != nil {
		t.Fatal(err)
	}
	if err := m.svc.Abort(ctx, "sb"); err != nil {
		t.Fatal(err)
	}
	evs, err := m.st.Read(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range evs {
		if e.Provider != "b" {
			t.Errorf("seq %d %s provider %q, want b", e.Seq, e.Type, e.Provider)
		}
	}
	if want := []string{"provider.permission.asked", transitioned, transitioned, transitioned, transitioned,
		"provider.session.status", transitioned, transitioned, "node.prompt", "node.abort"}; !reflect.DeepEqual(types(t, m.st), want) {
		t.Fatalf("rows %v, want %v", types(t, m.st), want)
	}
}

func TestRecoveryPerMember(t *testing.T) {
	m := newMulti(t, false)
	// a is durable: its DISPATCHED command whose permission a still holds fails as
	// "never reached", its ACKNOWLEDGED one is left to the live stream. The rows carry no
	// provider, so a owns them through its session.
	pa1 := m.strand(t, m.a, "sa", "pa1", "", Requested, Accepted, Dispatched)
	pa2 := m.strand(t, m.a, "sa", "pa2", "", Requested, Accepted, Dispatched, Acknowledged)
	// b is non-durable: its ACKNOWLEDGED command fails as interrupted.
	pb := m.strand(t, m.b, "sb", "pb", "b", Requested, Accepted, Dispatched, Acknowledged)
	pbCause := newestSeq(t, m.st, pb)

	if err := m.svc.RunRecovery(ctx); err != nil {
		t.Fatal(err)
	}
	wantTrail(t, m.st, pa1, Requested, Accepted, Dispatched, Failed)
	if p := latestPayload(t, m.st, pa1); p.ErrorMessage != "the reply never reached the provider; approve again to retry" {
		t.Fatalf("pa1 failed with %q, want the durable rule's message", p.ErrorMessage)
	}
	wantTrail(t, m.st, pa2, Requested, Accepted, Dispatched, Acknowledged)
	wantTrail(t, m.st, pb, Requested, Accepted, Dispatched, Acknowledged, Failed)
	wantInterrupted(t, m.st, pb, pbCause)
	if got := newestProvider(t, m.st, pa1); got != "a" {
		t.Fatalf("pa1's recovery row provider %q, want a", got)
	}
	if got := newestProvider(t, m.st, pb); got != "b" {
		t.Fatalf("pb's recovery row provider %q, want b", got)
	}
	// a was asked about its own session only; b, non-durable, was asked nothing.
	if got, want := m.a.asked(), []string{"unresolved", "status"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("a's truth queries %v, want %v (sa is busy, so no session errors)", got, want)
	}
	if got := m.b.asked(); len(got) != 0 {
		t.Fatalf("b's truth queries %v, want none", got)
	}
}

func TestRecoveryPerMemberAsksErrorsOfOwnSessionsOnly(t *testing.T) {
	m := newMulti(t, false)
	caps := m.b.Capabilities()
	caps.PermissionsDurable = true
	m.b.SetCapabilities(caps) // both durable here: each asks about its own sessions
	pa := m.strand(t, m.a, "sa", "pa", "", Requested, Accepted, Dispatched)
	pb := m.strand(t, m.b, "sb", "pb", "b", Requested, Accepted, Dispatched)
	m.a.ResolveExternally("pa")
	m.b.ResolveExternally("pb")
	idleAt(m.a.Fake, "sa")
	idleAt(m.b.Fake, "sb")
	if err := m.svc.RunRecovery(ctx); err != nil {
		t.Fatal(err)
	}
	wantTrail(t, m.st, pa, Requested, Accepted, Dispatched, Acknowledged, Executing, Succeeded)
	wantTrail(t, m.st, pb, Requested, Accepted, Dispatched, Acknowledged, Executing, Succeeded)
	if got, want := m.a.asked(), []string{"unresolved", "status", `errors:["sa"]`}; !reflect.DeepEqual(got, want) {
		t.Fatalf("a's truth queries %v, want %v", got, want)
	}
	if got, want := m.b.asked(), []string{"unresolved", "status", `errors:["sb"]`}; !reflect.DeepEqual(got, want) {
		t.Fatalf("b's truth queries %v, want %v", got, want)
	}
}

func TestRecoverySkipsUnavailableMember(t *testing.T) {
	m := newMulti(t, true)
	pa := m.strand(t, m.a, "sa", "pa", "", Requested, Accepted, Dispatched)
	pb := m.strand(t, m.b, "sb", "pb", "b", Requested, Accepted, Dispatched)
	// A session no member owns: nobody may decide its command.
	px := m.strand(t, nil, "sx", "px", "", Requested, Accepted, Dispatched)
	if err := m.svc.RunRecovery(ctx); err != nil {
		t.Fatalf("RunRecovery = %v, want nil: a down member is skipped, not an error", err)
	}
	wantTrail(t, m.st, pa, Requested, Accepted, Dispatched, Failed)
	wantTrail(t, m.st, pb, Requested, Accepted, Dispatched)
	wantTrail(t, m.st, px, Requested, Accepted, Dispatched)
	if got := m.b.asked(); len(got) != 0 {
		t.Fatalf("down b was asked %v", got)
	}
}

func TestReconcileSkipsUnavailableMember(t *testing.T) {
	m := newMulti(t, true)
	m.ask(t, nil, "sa", "pa", "a") // a ghost a no longer holds
	m.ask(t, nil, "sb", "pb", "b") // b is down: nobody can say whether it still holds pb
	m.ask(t, nil, "sx", "px", "")  // no owner at all
	if err := m.svc.ReconcileApprovals(ctx); err != nil {
		t.Fatalf("ReconcileApprovals = %v, want nil", err)
	}
	rows := rowsOf(t, m.st, "provider.permission.replied")
	if len(rows) != 1 || repliedPayload(t, rows[0]).PermissionID != "pa" || rows[0].Provider != "a" {
		t.Fatalf("replied rows %+v, want only pa expired, from a", rows)
	}
	if got := pendingIDs(t, m.st); !reflect.DeepEqual(got, []string{"pb", "px"}) {
		t.Fatalf("pending = %v, want [pb px]", got)
	}
}

func TestRecoverMemberLater(t *testing.T) {
	m := newMulti(t, true)
	// b is non-durable and comes back restarted, holding nothing: neither fake call is made.
	pb := m.strand(t, nil, "sb", "pb", "b", Requested, Accepted, Dispatched, Acknowledged)
	m.ask(t, nil, "sb", "pg", "b")
	if err := m.svc.RunRecovery(ctx); err != nil {
		t.Fatal(err)
	}
	if err := m.svc.ReconcileApprovals(ctx); err != nil {
		t.Fatal(err)
	}
	head, _ := m.st.Head(ctx)
	if err := m.svc.RecoverMember(ctx, "b"); err != nil {
		t.Fatalf("RecoverMember of a down member = %v, want nil", err)
	}
	if err := m.svc.RecoverMember(ctx, "nobody"); err != nil {
		t.Fatalf("RecoverMember of an unknown member = %v, want nil", err)
	}
	if after, _ := m.st.Head(ctx); after != head {
		t.Fatalf("recovering an unavailable member wrote %d rows", after-head)
	}

	m.b.down.Store(false)
	m.retry()
	for name := ""; name != "b"; { // a's own signal from the first Connect may come first
		select {
		case name = <-m.up:
		case <-time.After(5 * time.Second):
			t.Fatal("b never became available")
		}
	}
	cause := newestSeq(t, m.st, pb)
	if err := m.svc.RecoverMember(ctx, "b"); err != nil {
		t.Fatal(err)
	}
	wantTrail(t, m.st, pb, Requested, Accepted, Dispatched, Acknowledged, Failed)
	wantInterrupted(t, m.st, pb, cause)
	var expired []string
	for _, e := range rowsOf(t, m.st, "provider.permission.replied") {
		if e.Provider != "b" {
			t.Fatalf("expiry row provider %q, want b", e.Provider)
		}
		expired = append(expired, repliedPayload(t, e).PermissionID)
	}
	// b lists nothing, so both of its approvals expire.
	if !reflect.DeepEqual(expired, []string{"pb", "pg"}) {
		t.Fatalf("expired %v, want [pb pg]", expired)
	}
}

func TestRecoveryMemberFailureDoesNotStopOthers(t *testing.T) {
	boom := errors.New("a's truth endpoint is down")
	m := newMulti(t, false)
	m.a.UnresolvedPermissionsErr = boom
	pa := m.strand(t, m.a, "sa", "pa", "", Requested, Accepted, Dispatched)
	pb := m.strand(t, nil, "sb", "pb", "b", Requested, Accepted, Dispatched)
	err := m.svc.RunRecovery(ctx)
	if !errors.Is(err, boom) || !strings.HasPrefix(err.Error(), "a: ") {
		t.Fatalf("RunRecovery = %v, want a's query error, named", err)
	}
	wantTrail(t, m.st, pa, Requested, Accepted, Dispatched)
	wantTrail(t, m.st, pb, Requested, Accepted, Dispatched, Failed)
	m.ask(t, nil, "sb", "pg", "b")
	if err := m.svc.ReconcileApprovals(ctx); !errors.Is(err, boom) {
		t.Fatalf("ReconcileApprovals = %v, want a's query error", err)
	}
	if got := pendingIDs(t, m.st); !reflect.DeepEqual(got, []string{"pa"}) {
		t.Fatalf("pending = %v, want only a's pa left: b's are expired despite a", got)
	}
}

// RecoverMember is called from the Router's goroutine while Run ingests: both take mu, and
// neither may wait on the other while holding it.
func TestRecoverMemberWhileRunning(t *testing.T) {
	m := newMulti(t, false)
	pb := m.strand(t, nil, "sb", "pb", "b", Requested, Accepted, Dispatched)
	ch := make(chan provider.Event)
	rctx, stop := context.WithCancel(ctx)
	ran := make(chan error, 1)
	go func() { ran <- m.svc.Run(rctx, ch) }()
	recovered := make(chan error, 1)
	go func() { recovered <- m.svc.RecoverMember(ctx, "b") }()
	for range 20 {
		ch <- provider.Event{Type: provider.SessionStatus, SessionID: "sa", Provider: "a", Raw: []byte(`{"status":{"type":"busy"}}`)}
	}
	select {
	case err := <-recovered:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("RecoverMember never returned")
	}
	stop()
	if err := <-ran; !errors.Is(err, context.Canceled) {
		t.Fatalf("Run = %v", err)
	}
	wantTrail(t, m.st, pb, Requested, Accepted, Dispatched, Failed)
}

// A member whose recovery failed is not reconciled: the stranded DISPATCHED command keeps its
// approval card, exactly as nodeapp skips ReconcileApprovals after a failed RunRecovery.
func TestRecoverMemberSkipsReconcileAfterFailedRecovery(t *testing.T) {
	boom := errors.New("a's status endpoint is down")
	m := newMulti(t, false)
	pa := m.strand(t, nil, "sa", "pa", "a", Requested, Accepted, Dispatched) // a does not list pa
	m.a.SessionStatusMapErr = boom
	if err := m.svc.RecoverMember(ctx, "a"); !errors.Is(err, boom) {
		t.Fatalf("RecoverMember = %v, want the recovery error", err)
	}
	wantTrail(t, m.st, pa, Requested, Accepted, Dispatched)
	if rows := rowsOf(t, m.st, "provider.permission.replied"); len(rows) != 0 {
		t.Fatalf("reconcile expired %d approvals after a failed recovery", len(rows))
	}
	if got := pendingIDs(t, m.st); !reflect.DeepEqual(got, []string{"pa"}) {
		t.Fatalf("pending = %v, want [pa]", got)
	}
}

// A command whose rows predate provider tagging takes the provider of the event that advances it.
func TestIngestTagsUntaggedCommandWithEventProvider(t *testing.T) {
	m := newMulti(t, false)
	id := m.strand(t, nil, "sb", "pb", "", Requested, Accepted, Dispatched, Acknowledged)
	head, _ := m.st.Head(ctx)
	if err := m.svc.Ingest(ctx, provider.Event{Type: provider.SessionStatus, SessionID: "sb", Provider: "b",
		Raw: []byte(`{"status":{"type":"idle"}}`)}); err != nil {
		t.Fatal(err)
	}
	wantTrail(t, m.st, id, Requested, Accepted, Dispatched, Acknowledged, Executing, Succeeded)
	evs, err := m.st.ReadN(ctx, head, 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range evs {
		if e.Provider != "b" {
			t.Errorf("seq %d %s provider %q, want b", e.Seq, e.Type, e.Provider)
		}
	}
}
