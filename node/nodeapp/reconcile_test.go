package nodeapp

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"tsukuru/node/internal/events"
	"tsukuru/node/internal/provider"
	"tsukuru/node/internal/provider/fake"
)

// ghost writes one permission.asked row with no reply and no command into path: the card a
// Node that died left behind. It is the fake's row, so the Router knows whose it is.
func ghost(t *testing.T, path, session, pid string) {
	t.Helper()
	st, err := events.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	b, err := json.Marshal(map[string]string{"session_id": session, "permission_id": pid})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Append(context.Background(), nil, events.Event{TS: time.Now().UTC().Format(time.RFC3339Nano),
		Type: "provider.permission.asked", SessionID: session, Provider: "fake", Payload: b}); err != nil {
		t.Fatal(err)
	}
}

// orderProbe records the provider calls startup makes, and whether the listener was already
// bound when each one happened.
type orderProbe struct {
	*fake.Fake
	addr  string
	mu    sync.Mutex
	calls []string
	bound []bool
}

func (o *orderProbe) note(name string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.calls = append(o.calls, name)
	o.bound = append(o.bound, !refused(o.addr))
}

func (o *orderProbe) Connect(ctx context.Context) (<-chan provider.Event, error) {
	o.note("connect")
	return o.Fake.Connect(ctx)
}

func (o *orderProbe) UnresolvedPermissions(ctx context.Context) ([]string, error) {
	o.note("unresolved")
	return o.Fake.UnresolvedPermissions(ctx)
}

func (o *orderProbe) SessionStatusMap(ctx context.Context) (map[string]string, error) {
	o.note("status")
	return o.Fake.SessionStatusMap(ctx)
}

func (o *orderProbe) SessionErrors(ctx context.Context, sids []string) (map[string]json.RawMessage, error) {
	o.note("errors")
	return o.Fake.SessionErrors(ctx, sids)
}

// TestRunStartupOrderConnectRecoveryReconcileListen: the reconcile asks the provider after
// Connect and after recovery's own truth queries, and before anything is bound.
func TestRunStartupOrderConnectRecoveryReconcileListen(t *testing.T) {
	db := filepath.Join(t.TempDir(), "tsukuru.db")
	stranded(t, db, "s1", "p1", "cmd-1")
	ghost(t, db, "s2", "p2")
	addr := freeAddr(t)
	o := &orderProbe{Fake: fake.New(), addr: addr}
	swapProvider(t, func() (provider.Provider, error) { return o, nil })

	n := start(t, map[string]string{"TSUKURU_ADDR": addr, "TSUKURU_DB_PATH": db})
	base, tok, _ := strings.Cut(n.url(), "/#token=")
	code, body := call(t, "GET", base+"/api/v1/events?from_seq=0", tok, "")
	if code != 200 {
		t.Fatalf("GET /events: %d %q", code, body)
	}
	o.mu.Lock()
	got, bound := slices.Clone(o.calls), slices.Clone(o.bound)
	o.mu.Unlock()
	// The fake connects during the first Connect pass, so the Router's OnAvailable may also run
	// RecoverMember once the late hook is installed. Startup recovery already left nothing
	// stranded, so that pass adds only its reconcile query, at any time: it is idempotent and
	// takes the service lock, so only the startup sequence before it is held to an order.
	want := []string{"connect", "unresolved", "status", "errors", "unresolved"}
	if len(got) < len(want) || !slices.Equal(got[:len(want)], want) {
		t.Fatalf("provider calls during startup:\n got %v\nwant %v (connect, recovery's three queries, the reconcile's)", got, want)
	}
	if late := got[len(want):]; len(late) > 1 || (len(late) == 1 && late[0] != "unresolved") {
		t.Fatalf("calls after startup: %v, want at most the late pass's one reconcile query", late)
	}
	if slices.Contains(bound[:len(want)], true) {
		t.Error("the port was bound while startup was still talking to the provider")
	}
	if rows := eventLines(t, body); !slices.Contains(rows, "provider.permission.replied") {
		t.Errorf("the ghost was not expired before the first response: %v", rows)
	}
}

// TestRunExpiryVisibleToFirstEventsRequest: while the reconcile waits on the provider nothing
// accepts a connection, and the first GET /events already carries the expiry row.
func TestRunExpiryVisibleToFirstEventsRequest(t *testing.T) {
	db := filepath.Join(t.TempDir(), "tsukuru.db")
	ghost(t, db, "s1", "p1")
	addr := freeAddr(t)
	entered, release := make(chan struct{}, 1), make(chan struct{})
	open := sync.OnceFunc(func() { close(release) })
	t.Cleanup(open)
	swapProvider(t, func() (provider.Provider, error) {
		return &gatedTruth{fake.New(), entered, release}, nil
	})

	n := start(t, map[string]string{"TSUKURU_ADDR": addr, "TSUKURU_DB_PATH": db})
	if !awaitingTruth(t, entered) {
		t.Fatalf("the reconcile never asked the provider; stderr:\n%s", n.out)
	}
	if !refused(addr) {
		t.Fatal("something accepts connections while the reconcile is still running")
	}
	open()

	base, tok, _ := strings.Cut(n.url(), "/#token=")
	code, body := call(t, "GET", base+"/api/v1/events?from_seq=0", tok, "")
	if code != 200 {
		t.Fatalf("the first GET /events answered %d %q", code, body)
	}
	want := []string{"provider.permission.asked", "provider.permission.replied"}
	if got := eventLines(t, body); !slices.Equal(got, want) {
		t.Fatalf("the first response's rows:\n got %v\nwant %v", got, want)
	}
	if ids := approvals(t, base, tok); len(ids) != 0 {
		t.Fatalf("pending approvals after the expiry: %v, want none", ids)
	}
}

// TestRunReconcileErrorLoggedAndServes: a failing provider query skips the reconcile only.
// The Node logs it, binds and serves, and the card stays for the next start to retry.
func TestRunReconcileErrorLoggedAndServes(t *testing.T) {
	const boom = "the truth endpoint is down"
	db := filepath.Join(t.TempDir(), "tsukuru.db")
	ghost(t, db, "s1", "p1")
	f := fake.New()
	f.UnresolvedPermissionsErr = errors.New(boom)
	swapProvider(t, func() (provider.Provider, error) { return f, nil })

	n := start(t, map[string]string{"TSUKURU_DB_PATH": db})
	base, tok, _ := strings.Cut(n.url(), "/#token=")
	code, body := call(t, "GET", base+"/api/v1/events?from_seq=0", tok, "")
	if code != 200 {
		t.Fatalf("GET /events: %d %q", code, body)
	}
	if got, want := eventLines(t, body), []string{"provider.permission.asked"}; !slices.Equal(got, want) {
		t.Fatalf("rows after a failed reconcile query:\n got %v\nwant %v", got, want)
	}
	if ids := approvals(t, base, tok); !slices.Equal(ids, []string{"s1"}) {
		t.Fatalf("pending approvals %v, want the ghost left alone", ids)
	}
	if out := n.out.String(); !strings.Contains(out, "msg=reconcile err=") || !strings.Contains(out, boom) {
		t.Errorf("the failed reconcile was not logged:\n%s", out)
	}
}

// TestRunSkipsReconcileWhenRecoveryFails: when recovery returned an error the reconcile is
// not run at all (an approval of a still-stranded command must not be expired under it), and
// the skip is logged. TestRunTruthQueryFailureStillServes pins the same boot's exact rows.
func TestRunSkipsReconcileWhenRecoveryFails(t *testing.T) {
	db := filepath.Join(t.TempDir(), "tsukuru.db")
	stranded(t, db, "s1", "p1", "cmd-1")
	ghost(t, db, "s2", "p2") // the reconcile would expire this one: the provider has no p2
	f := fake.New()
	f.SessionStatusMapErr = errors.New("the truth endpoint is down")
	swapProvider(t, func() (provider.Provider, error) { return f, nil })

	n := start(t, map[string]string{"TSUKURU_DB_PATH": db})
	base, tok, _ := strings.Cut(n.url(), "/#token=")
	code, body := call(t, "GET", base+"/api/v1/events?from_seq=0", tok, "")
	if code != 200 {
		t.Fatalf("GET /events: %d %q", code, body)
	}
	want := []string{
		"provider.permission.asked",
		"cmd-1 command.transitioned:REQUESTED",
		"cmd-1 command.transitioned:ACCEPTED",
		"cmd-1 command.transitioned:DISPATCHED",
		"provider.permission.asked",
	}
	if got := eventLines(t, body); !slices.Equal(got, want) {
		t.Fatalf("rows after a failed recovery:\n got %v\nwant %v", got, want)
	}
	if out := n.out.String(); !strings.Contains(out, `msg="reconcile skipped"`) || !strings.Contains(out, "msg=recovery") {
		t.Errorf("the skipped reconcile was not logged:\n%s", out)
	}
}

// TestRunReconcileIdempotentAcrossRestarts: the second boot finds the expiry already in the
// log and appends nothing.
func TestRunReconcileIdempotentAcrossRestarts(t *testing.T) {
	db := filepath.Join(t.TempDir(), "tsukuru.db")
	ghost(t, db, "s1", "p1")
	n := start(t, map[string]string{"TSUKURU_DB_PATH": db})
	n.open()
	n.cancel()
	if code := n.exit(); code != 0 {
		t.Fatalf("exit %d; stderr:\n%s", code, n.out)
	}
	first := logLines(t, db)
	if want := []string{"provider.permission.asked", "provider.permission.replied"}; !slices.Equal(first, want) {
		t.Fatalf("first boot rows:\n got %v\nwant %v", first, want)
	}

	n2 := start(t, map[string]string{"TSUKURU_DB_PATH": db})
	n2.open()
	n2.cancel()
	if code := n2.exit(); code != 0 {
		t.Fatalf("exit %d; stderr:\n%s", code, n2.out)
	}
	if second := logLines(t, db); !slices.Equal(second, first) {
		t.Fatalf("second boot changed the log:\n got %v\nwant %v", second, first)
	}
}

// TestRunReconcilesUntaggedApprovalOfUnlistedSession: a pending approval written before rows
// named their provider, of a session the provider no longer lists, is still expired at boot,
// as when a single provider reconciled the whole log.
func TestRunReconcilesUntaggedApprovalOfUnlistedSession(t *testing.T) {
	db := filepath.Join(t.TempDir(), "tsukuru.db")
	st, err := events.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(map[string]string{"session_id": "old", "permission_id": "p1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Append(context.Background(), nil, events.Event{TS: time.Now().UTC().Format(time.RFC3339Nano),
		Type: "provider.permission.asked", SessionID: "old", Payload: b}); err != nil { // no provider: NULL
		t.Fatal(err)
	}
	st.Close()
	swapProvider(t, func() (provider.Provider, error) { return fake.New(), nil })

	n := start(t, map[string]string{"TSUKURU_DB_PATH": db})
	base, tok, _ := strings.Cut(n.url(), "/#token=")
	code, body := call(t, "GET", base+"/api/v1/events?from_seq=0", tok, "")
	if code != 200 {
		t.Fatalf("GET /events: %d %q", code, body)
	}
	if got, want := eventLines(t, body), []string{"provider.permission.asked", "provider.permission.replied"}; !slices.Equal(got, want) {
		t.Fatalf("rows after startup:\n got %v\nwant %v", got, want)
	}
	if ids := approvals(t, base, tok); len(ids) != 0 {
		t.Fatalf("pending approvals %v, want the untagged one expired", ids)
	}
}
