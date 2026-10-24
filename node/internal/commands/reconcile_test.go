package commands

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"tsukuru/node/internal/events"
	"tsukuru/node/internal/provider"
	"tsukuru/node/internal/provider/fake"
)

const expiredRaw = `{"synthetic":true,"reason":"expired"}`

// pendingIDs is the permission ids the log still lists as awaiting a reply.
func pendingIDs(t *testing.T, st *events.Store) []string {
	t.Helper()
	_, as, err := st.Pending(ctx)
	if err != nil {
		t.Fatal(err)
	}
	out := []string{}
	for _, a := range as {
		out = append(out, a.PermissionID)
	}
	return out
}

// listed makes the fake report pid as unresolved (the provider still holds it) and records
// its asked row in the log.
func listed(t *testing.T, svc *Service, f *fake.Fake, sid, pid, project string) {
	t.Helper()
	f.Ask(sid, pid)
	askIn(t, svc, sid, pid, project)
}

// repliedPayload decodes a provider.permission.replied row.
func repliedPayload(t *testing.T, e events.Event) (p struct {
	SessionID    string          `json:"session_id"`
	PermissionID string          `json:"permission_id"`
	Raw          json.RawMessage `json:"raw"`
}) {
	t.Helper()
	if err := json.Unmarshal(e.Payload, &p); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestReconcileExpiresAbsentPermission(t *testing.T) {
	svc, st := newService(t, fake.New())
	askIn(t, svc, "s1", "p1", "proj-1") // the provider never heard of p1: a ghost
	if err := svc.ReconcileApprovals(ctx); err != nil {
		t.Fatal(err)
	}
	rows := rowsOf(t, st, "provider.permission.replied")
	if len(rows) != 1 {
		t.Fatalf("%d replied rows, want exactly one", len(rows))
	}
	e := rows[0]
	p := repliedPayload(t, e)
	if p.SessionID != "s1" || p.PermissionID != "p1" || string(p.Raw) != expiredRaw {
		t.Fatalf("replied payload %s, want session s1, permission p1, raw %s", e.Payload, expiredRaw)
	}
	if e.SessionID != "s1" || e.ProjectID != "proj-1" {
		t.Fatalf("replied row session=%q project=%q, want s1 / proj-1 from the asked row", e.SessionID, e.ProjectID)
	}
	// The audit invariant (auditProblems) keeps provider rows free of ids, so the expiry
	// carries neither a correlation nor a causation id; the permission id links it to its asked row.
	if e.CorrelationID != "" || e.CausationID != 0 {
		t.Fatalf("replied row carries ids corr=%q cause=%d, want none", e.CorrelationID, e.CausationID)
	}
	if got := pendingIDs(t, st); len(got) != 0 {
		t.Fatalf("pending after the expiry = %v, want none", got)
	}
}

func TestReconcileKeepsListedPermission(t *testing.T) {
	f := fake.New()
	svc, st := newService(t, f)
	askIn(t, svc, "s1", "p1", "")
	listed(t, svc, f, "s1", "p2", "")
	head, _ := st.Head(ctx)
	if err := svc.ReconcileApprovals(ctx); err != nil {
		t.Fatal(err)
	}
	rows := rowsOf(t, st, "provider.permission.replied")
	if len(rows) != 1 || repliedPayload(t, rows[0]).PermissionID != "p1" {
		t.Fatalf("replied rows %v, want only p1 expired", rows)
	}
	if got := pendingIDs(t, st); !reflect.DeepEqual(got, []string{"p2"}) {
		t.Fatalf("pending = %v, want [p2]", got)
	}
	if evs, _ := st.ReadN(ctx, head, 10); len(evs) != 1 {
		t.Fatalf("reconcile appended %d rows, want exactly one", len(evs))
	}
}

func TestReconcileQueryErrorWritesNothing(t *testing.T) {
	boom := errors.New("the truth endpoint is down")
	f := fake.New()
	f.UnresolvedPermissionsErr = boom
	svc, st := newService(t, f)
	askIn(t, svc, "s1", "p1", "")
	head, _ := st.Head(ctx)
	if err := svc.ReconcileApprovals(ctx); !errors.Is(err, boom) {
		t.Fatalf("ReconcileApprovals = %v, want the query error", err)
	}
	if evs, _ := st.ReadN(ctx, head, 10); len(evs) != 0 {
		t.Fatalf("a failed query still wrote %d rows", len(evs))
	}
	if got := pendingIDs(t, st); !reflect.DeepEqual(got, []string{"p1"}) {
		t.Fatalf("pending = %v, want p1 untouched", got)
	}
}

func TestReconcileQueryTimeoutSkips(t *testing.T) {
	f := fake.New()
	svc, st := newService(t, slowTruth{slow{f, 2 * time.Second}})
	svc.RecoveryTimeout = 30 * time.Millisecond
	askIn(t, svc, "s1", "p1", "")
	head, _ := st.Head(ctx)
	if err := svc.ReconcileApprovals(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("ReconcileApprovals = %v, want the recovery deadline", err)
	}
	if evs, _ := st.ReadN(ctx, head, 10); len(evs) != 0 {
		t.Fatalf("a timed-out query still wrote %d rows", len(evs))
	}
}

func TestReconcileNeverMovesCommands(t *testing.T) {
	f := fake.New()
	svc, st := newService(t, f)
	ack := crashThrough(t, svc, f, "p1", Requested, Accepted, Dispatched, Acknowledged)
	failed := crashThrough(t, svc, f, "p2", Requested, Accepted, Dispatched, Failed)
	f.ResolveExternally("p1") // the provider no longer holds either
	f.ResolveExternally("p2")
	head, _ := st.Head(ctx)
	if err := svc.ReconcileApprovals(ctx); err != nil {
		t.Fatal(err)
	}
	wantRows(t, delta(t, st, head), "provider.permission.replied", "provider.permission.replied")
	wantTrail(t, st, ack, Requested, Accepted, Dispatched, Acknowledged)
	wantTrail(t, st, failed, Requested, Accepted, Dispatched, Failed)
}

func TestReconcileOneTransactionPerExpiry(t *testing.T) {
	svc, st := newService(t, fake.New())
	askIn(t, svc, "s1", "p1", "")
	askIn(t, svc, "s1", "p2", "")
	head, _ := st.Head(ctx)

	// A crash right after the first expiry: the hook ends the run's context, so the next
	// expiry can only fail.
	cctx, crash := context.WithCancel(ctx)
	defer crash()
	hooks := 0
	svc.afterReconcileAppend = func() { hooks++; crash() }
	if err := svc.ReconcileApprovals(cctx); err == nil {
		t.Fatal("a run whose context ended mid-way returned nil")
	}
	if hooks != 1 {
		t.Fatalf("hook ran %d times, want once", hooks)
	}
	wantRows(t, delta(t, st, head), "provider.permission.replied")
	if got := pendingIDs(t, st); !reflect.DeepEqual(got, []string{"p2"}) {
		t.Fatalf("pending after the crash = %v, want [p2]", got)
	}

	// The next start expires only the rest.
	svc.afterReconcileAppend = nil
	mid, _ := st.Head(ctx)
	if err := svc.ReconcileApprovals(ctx); err != nil {
		t.Fatal(err)
	}
	wantRows(t, delta(t, st, mid), "provider.permission.replied")
	if got := pendingIDs(t, st); len(got) != 0 {
		t.Fatalf("pending after the second run = %v, want none", got)
	}
}

func TestReconcileIdempotent(t *testing.T) {
	svc, st := newService(t, fake.New())
	askIn(t, svc, "s1", "p1", "")
	if err := svc.ReconcileApprovals(ctx); err != nil {
		t.Fatal(err)
	}
	head, _ := st.Head(ctx)
	for i := range 3 {
		if err := svc.ReconcileApprovals(ctx); err != nil {
			t.Fatalf("run %d: %v", i+2, err)
		}
	}
	if after, _ := st.Head(ctx); after != head {
		t.Fatalf("re-running appended %d rows, want none", after-head)
	}
}

// replyCounter counts the replies that reach the provider.
type replyCounter struct {
	*fake.Fake
	n atomic.Int32
}

func (r *replyCounter) ReplyPermission(c context.Context, sid, pid string, rep provider.Reply) error {
	r.n.Add(1)
	return r.Fake.ReplyPermission(c, sid, pid, rep)
}

func TestApproveAfterExpiryRejectedAlreadyResolved(t *testing.T) {
	rc := &replyCounter{Fake: fake.New()}
	svc, st := newService(t, rc)
	askIn(t, svc, "s1", "p1", "")
	if err := svc.ReconcileApprovals(ctx); err != nil {
		t.Fatal(err)
	}
	id, err := svc.Approve(ctx, "p1", provider.Once)
	if err != nil {
		t.Fatal(err)
	}
	wantTrail(t, st, id, Requested, Rejected)
	if p := latestPayload(t, st, id); p.Reason != "already_resolved" {
		t.Fatalf("reason %q, want already_resolved", p.Reason)
	}
	if n := rc.n.Load(); n != 0 {
		t.Fatalf("%d replies reached the provider, want none", n)
	}
}

func TestReconcileNonDurableQueryFailureDoesNotBlockRecovery(t *testing.T) {
	boom := errors.New("must not block recovery")
	f := fake.New()
	nonDurable(f)
	f.UnresolvedPermissionsErr = boom
	svc, st := newService(t, f)
	id := crashThrough(t, svc, f, "p1", Requested, Accepted, Dispatched, Acknowledged)
	if err := svc.RunRecovery(ctx); err != nil {
		t.Fatalf("RunRecovery = %v, want nil: it makes no query", err)
	}
	wantTrail(t, st, id, Requested, Accepted, Dispatched, Acknowledged, Failed)
	head, _ := st.Head(ctx)
	if err := svc.ReconcileApprovals(ctx); !errors.Is(err, boom) {
		t.Fatalf("ReconcileApprovals = %v, want the query error", err)
	}
	if evs, _ := st.ReadN(ctx, head, 10); len(evs) != 0 {
		t.Fatalf("the skipped reconcile wrote %d rows", len(evs))
	}
	if got := pendingIDs(t, st); !reflect.DeepEqual(got, []string{"p1"}) {
		t.Fatalf("pending = %v, want p1 left for the next start", got)
	}
}

// A non-durable provider lists nothing after a restart, so every log-pending approval is
// expired, whatever its command did.
func TestReconcileNonDurableExpiresEveryPending(t *testing.T) {
	f := fake.New()
	nonDurable(f)
	svc, st := newService(t, f)
	askIn(t, svc, "s1", "p1", "A")
	askIn(t, svc, "s2", "p2", "B")
	fresh := fake.New() // the restarted adapter: nothing pending in memory
	nonDurable(fresh)
	svc.prov = fresh
	if err := svc.ReconcileApprovals(ctx); err != nil {
		t.Fatal(err)
	}
	rows := rowsOf(t, st, "provider.permission.replied")
	if len(rows) != 2 || rows[0].ProjectID != "A" || rows[1].ProjectID != "B" ||
		rows[0].SessionID != "s1" || rows[1].SessionID != "s2" {
		t.Fatalf("replied rows %+v, want s1/A then s2/B", rows)
	}
}

// One approval whose expiry cannot be written must not strand the others: the rest are still
// expired and the failure is returned. The failure comes from a trigger a second connection
// puts on the log file, so the test needs no production seam.
func TestReconcileContinuesPastAFailedExpiry(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log.db")
	st, err := events.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	svc := New(st, fake.New(), func() time.Time { return time.Unix(0, 0) })
	for _, pid := range []string{"p1", "p2", "p3"} { // p1 is asked first, so it is expired first
		askIn(t, svc, "s1", pid, "")
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TRIGGER no_p1 BEFORE INSERT ON events
WHEN NEW.type='provider.permission.replied' AND json_extract(NEW.payload,'$.permission_id')='p1'
BEGIN SELECT RAISE(ABORT,'expiry refused'); END`); err != nil {
		t.Fatal(err)
	}
	err = svc.ReconcileApprovals(ctx)
	if err == nil || !strings.Contains(err.Error(), "expiry refused") {
		t.Fatalf("ReconcileApprovals = %v, want the failed expiry returned", err)
	}
	var expired []string
	for _, e := range rowsOf(t, st, "provider.permission.replied") {
		expired = append(expired, repliedPayload(t, e).PermissionID)
	}
	if !reflect.DeepEqual(expired, []string{"p2", "p3"}) {
		t.Fatalf("expired %v, want [p2 p3]: one failed expiry stranded the rest", expired)
	}
	if got := pendingIDs(t, st); !reflect.DeepEqual(got, []string{"p1"}) {
		t.Fatalf("pending = %v, want only the failed p1", got)
	}
}
