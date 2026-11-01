package commands

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"modernc.org/sqlite"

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
	t.Cleanup(func() { auditLog(t, st) }) // registered last, so it runs before st.Close
	return New(st, p, func() time.Time { return time.Unix(0, 0) }), st
}

// auditLog fails t for every row auditProblems finds: the mechanical invariant behind every
// test that builds its Service with newService.
func auditLog(t *testing.T, st *events.Store) {
	t.Helper()
	for _, p := range auditProblems(st) {
		t.Error("audit: " + p)
	}
}

// auditProblems lists the rows that break the invariant: provider telemetry carries no ids, a
// command row cites an earlier row, node.prompt / node.abort open an operation (an op- id, no
// cause) and a node.error closes one (the same op id, citing the node.prompt / node.abort row). An
// idempotency_key appears only on an operation's first row: REQUESTED, node.prompt or node.abort.
func auditProblems(st *events.Store) (out []string) {
	evs, err := st.Read(ctx, 0)
	if err != nil { // ponytail: a store the test closed cannot be read back, so it goes unaudited
		return nil
	}
	bySeq := map[int64]events.Event{}
	for _, e := range evs {
		bySeq[e.Seq] = e
	}
	for _, e := range evs {
		// A key lives on an operation's first row only: a REQUESTED command row, node.prompt or
		// node.abort. A separate if, so a row can break this rule and one below.
		var k struct {
			Key   string `json:"idempotency_key"`
			State State  `json:"state"`
		}
		decoded := json.Unmarshal(e.Payload, &k) == nil
		first := e.Type == "node.prompt" || e.Type == "node.abort" || (e.Type == transitioned && k.State == Requested)
		if decoded && k.Key != "" && !first {
			out = append(out, fmt.Sprintf("seq %d %s carries idempotency_key; only an operation's first row may", e.Seq, e.Type))
		}
		switch {
		case e.Type == "node.prompt" || e.Type == "node.abort":
			if !opIDRe.MatchString(e.CorrelationID) || e.CausationID != 0 {
				out = append(out, fmt.Sprintf("seq %d %s corr=%q cause=%d, want an op- id and no cause", e.Seq, e.Type, e.CorrelationID, e.CausationID))
			}
		case e.Type == "node.error":
			op := bySeq[e.CausationID]
			if !opIDRe.MatchString(e.CorrelationID) || e.CausationID <= 0 || e.CausationID >= e.Seq ||
				(op.Type != "node.prompt" && op.Type != "node.abort") || op.CorrelationID != e.CorrelationID {
				out = append(out, fmt.Sprintf("seq %d node.error corr=%q cites %d (%s), want an op- id and the node.prompt / node.abort row of that op", e.Seq, e.CorrelationID, e.CausationID, op.Type))
			}
		case strings.HasPrefix(e.Type, "provider."):
			if e.CorrelationID != "" || e.CausationID != 0 {
				out = append(out, fmt.Sprintf("seq %d %s carries ids corr=%q cause=%d", e.Seq, e.Type, e.CorrelationID, e.CausationID))
			}
		case e.Type == transitioned:
			var p payload
			if err := json.Unmarshal(e.Payload, &p); err != nil {
				out = append(out, fmt.Sprintf("seq %d payload: %v", e.Seq, err))
			} else if e.CausationID <= 0 || e.CausationID >= e.Seq {
				out = append(out, fmt.Sprintf("seq %d %s %s cites %d, want 0 < cause < seq", e.Seq, e.CorrelationID, p.State, e.CausationID))
			}
		}
	}
	return out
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
			if err := svc.step(ctx, nil, c, tc.to, 1, nil); err == nil {
				t.Fatalf("%s -> %s: no error", tc.from, tc.to)
			}
			if got := len(types(t, st)); got != before {
				t.Fatalf("%d events appended on a refused transition", got-before)
			}
			if c.State != tc.from || c.lastSeq != 0 {
				t.Fatalf("state %s lastSeq %d, want unchanged %s and 0", c.State, c.lastSeq, tc.from)
			}
		})
	}
	// a legal edge still writes, citing the row it reacts to, and remembers its own seq
	if err := svc.Ingest(ctx, provider.Event{Type: provider.PermissionAsked, SessionID: "s1", PermissionID: "p1"}); err != nil {
		t.Fatal(err)
	}
	c := &cmd{payload: payload{CommandID: "c1", State: Requested}, session: "s1"}
	if err := svc.step(ctx, nil, c, Accepted, 1, nil); err != nil || c.State != Accepted || len(types(t, st)) != 2 {
		t.Fatalf("legal step: err=%v state=%s events=%v", err, c.State, types(t, st))
	}
	if got := links(t, st, "c1"); !reflect.DeepEqual(got, []link{{Accepted, 2, 1}}) || c.lastSeq != 2 {
		t.Fatalf("rows %+v lastSeq %d, want ACCEPTED seq 2 citing 1 and lastSeq 2", got, c.lastSeq)
	}
}

// A step whose write fails leaves the command exactly as it was: same state, same lastSeq.
func TestStepKeepsLastSeqWhenWriteFails(t *testing.T) {
	svc, st := newService(t, fake.New())
	if err := svc.Ingest(ctx, provider.Event{Type: provider.PermissionAsked, SessionID: "s1", PermissionID: "p1"}); err != nil {
		t.Fatal(err)
	}
	c := &cmd{payload: payload{CommandID: "c1", State: Requested}, session: "s1"}
	if err := svc.step(ctx, nil, c, Accepted, 1, nil); err != nil || c.lastSeq != 2 {
		t.Fatalf("first step: err=%v lastSeq=%d, want nil and 2", err, c.lastSeq)
	}
	st.Close() // every append now fails
	if err := svc.step(ctx, nil, c, Dispatched, c.lastSeq, nil); err == nil {
		t.Fatal("step on a closed store: no error")
	}
	if c.State != Accepted || c.lastSeq != 2 {
		t.Fatalf("state %s lastSeq %d after a failed write, want ACCEPTED and 2", c.State, c.lastSeq)
	}
}

// step cites exactly the cause it is given: 0 stays NULL even when the command already has a
// lastSeq. A fallback to lastSeq would hide a caller that forgot its cause behind a chain link.
// The Service is built by hand: newService's audit would reject the row on purpose.
func TestStepCauseZeroIsNotAFallback(t *testing.T) {
	st, err := events.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := New(st, fake.New(), func() time.Time { return time.Unix(0, 0) })
	c := &cmd{payload: payload{CommandID: "c1", State: Dispatched}, session: "s1", lastSeq: 7}
	if err := svc.step(ctx, nil, c, Acknowledged, 0, nil); err != nil {
		t.Fatal(err)
	}
	if got := links(t, st, "c1"); !reflect.DeepEqual(got, []link{{Acknowledged, 1, 0}}) || c.lastSeq != 1 {
		t.Fatalf("rows %+v lastSeq %d, want ACKNOWLEDGED seq 1 with NULL cause and lastSeq 1", got, c.lastSeq)
	}
}

// The audit has to see what it guards: a log with broken rows among good ones reports
// exactly the broken ones.
func TestAuditFindsBrokenRows(t *testing.T) {
	st, err := events.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	rowR := func(typ, corr string, cause int64, s State, reason string) {
		b, _ := json.Marshal(payload{CommandID: "c1", State: s, Reason: reason})
		if _, err := st.Append(ctx, nil, events.Event{TS: "t", Type: typ, SessionID: "s1", CorrelationID: corr, CausationID: cause, Payload: b}); err != nil {
			t.Fatal(err)
		}
	}
	row := func(typ, corr string, cause int64, s State) { rowR(typ, corr, cause, s, "") }
	row("provider.session.status", "", 0, "")          // 1 ok
	row("provider.permission.asked", "x", 0, "")       // 2 correlated telemetry
	row("provider.permission.replied", "", 1, "")      // 3 caused telemetry
	row(transitioned, "c1", 1, Requested)              // 4 ok
	row(transitioned, "c1", 0, Accepted)               // 5 no cause
	row(transitioned, "c1", 6, Dispatched)             // 6 cites itself
	row(transitioned, "c1", 9, Dispatched)             // 7 cites a later row
	row(transitioned, "c1", 4, Rejected)               // 8 ok
	row(transitioned, "c1", 0, Acknowledged)           // 9 no cause: every state is held to the rule
	row(transitioned, "c1", 0, Executing)              // 10 no cause
	row(transitioned, "c1", 0, Succeeded)              // 11 no cause
	row(transitioned, "c1", 0, Failed)                 // 12 no cause
	row(transitioned, "c1", 8, Acknowledged)           // 13 ok
	rowR(transitioned, "c1", 0, Cancelled, "aborted")  // 14 no cause: Abort's rows are held to the rule too
	rowR(transitioned, "c1", 13, Cancelled, "aborted") // 15 ok
	const opA, opB = "op-0123456789abcdef", "op-aaaaaaaaaaaaaaaa"
	row("node.prompt", opA, 0, "")                   // 16 ok
	row("node.prompt", "", 0, "")                    // 17 no op id
	row("node.prompt", opA, 3, "")                   // 18 an operation has no cause
	row("node.abort", "op-xyz", 0, "")               // 19 malformed op id
	row("node.abort", "op-0123456789ABCDEF", 0, "")  // 20 op id is lowercase hex
	row("node.abort", opB, 0, "")                    // 21 ok
	row("node.error", opA, 16, "")                   // 22 ok: cites its node.prompt
	row("node.error", opA, 0, "")                    // 23 no cause
	row("node.error", opA, 24, "")                   // 24 cites itself
	row("node.error", "op-bbbbbbbbbbbbbbbb", 16, "") // 25 cites the node.prompt of another op
	row("node.error", "", 16, "")                    // 26 no op id
	row("node.error", opA, 22, "")                   // 27 cites a node.error, not an operation
	row("node.error", opB, 21, "")                   // 28 ok: cites its node.abort
	row("node.error", opB, 30, "")                   // 29 cites a later row
	// An idempotency_key belongs on an operation's first row only. Each key is distinct because
	// ux_idem_key is live here, and each row breaks no other rule.
	const opC, opD = "op-cccccccccccccccc", "op-dddddddddddddddd"
	rowK := func(typ, corr string, cause int64, s State, key string) {
		b, _ := json.Marshal(payload{CommandID: "c2", State: s, IdempotencyKey: key})
		if _, err := st.Append(ctx, nil, events.Event{TS: "t", Type: typ, SessionID: "s1", CorrelationID: corr, CausationID: cause, Payload: b}); err != nil {
			t.Fatal(err)
		}
	}
	rowK(transitioned, "c2", 1, Requested, "k1")     // 30 ok: a command's first row
	rowK(transitioned, "c2", 30, Accepted, "k2")     // 31 key on a later command row
	rowK("node.prompt", opC, 0, "", "k3")            // 32 ok: a prompt's first row
	rowK("node.abort", opD, 0, "", "k4")             // 33 ok: an abort's first row
	rowK("node.error", opC, 32, "", "k5")            // 34 key on the row that closes an operation
	rowK("provider.session.status", "", 0, "", "k6") // 35 key on provider telemetry
	rowK(transitioned, "c2", 30, Cancelled, "k7")    // 36 key on a cancellation
	got := auditProblems(st)
	wantSeqs := []string{"seq 2 ", "seq 3 ", "seq 5 ", "seq 6 ", "seq 7 ", "seq 9 ", "seq 10 ", "seq 11 ", "seq 12 ", "seq 14 ",
		"seq 17 ", "seq 18 ", "seq 19 ", "seq 20 ", "seq 23 ", "seq 24 ", "seq 25 ", "seq 26 ", "seq 27 ", "seq 29 ",
		"seq 31 ", "seq 34 ", "seq 35 ", "seq 36 "}
	for i, seq := range wantSeqs {
		if i >= len(got) || !strings.HasPrefix(got[i], seq) {
			t.Fatalf("problems %q, want exactly rows %s", got, wantSeqs)
		}
	}
	if len(got) != len(wantSeqs) {
		t.Fatalf("problems %q, want exactly rows %s", got, wantSeqs)
	}
}

// A secret carried by a provider.permission.asked event must be scrubbed before the
// append-only log stores the row.
func TestIngestScrubsSecretsInPermissionAsked(t *testing.T) {
	svc, st := newService(t, fake.New())
	svc.Secrets = []string{"nodepairingcodevalue"}
	raw := []byte(`{"command":"rm -rf /tmp/x --password=hunter2 --token=abc123","ghp":"ghp_abc1234567890abc1234567890abc1234567"}`)
	if err := svc.Ingest(ctx, provider.Event{Type: provider.PermissionAsked, SessionID: "s1", PermissionID: "p1", Raw: raw}); err != nil {
		t.Fatal(err)
	}
	rows := rowsOf(t, st, "provider.permission.asked")
	if len(rows) != 1 {
		t.Fatalf("got %d asked rows, want 1", len(rows))
	}
	stored := string(rows[0].Payload)
	for _, forbidden := range []string{"hunter2", "abc123", "ghp_abc1234567890", "nodepairingcodevalue"} {
		if strings.Contains(stored, forbidden) {
			t.Errorf("stored payload still contains %q: %s", forbidden, stored)
		}
	}
	for _, wanted := range []string{"password=[scrubbed]", "token=[scrubbed]", "ghp_[scrubbed]", "[scrubbed]", "rm -rf"} {
		if !strings.Contains(stored, wanted) {
			t.Errorf("stored payload missing %q: %s", wanted, stored)
		}
	}
}

// A v2 asked event carries the whole request (action, resources, save, source); that raw
// provider data is scrubbed like any other asked payload before the log stores it.
func TestSecretsScrubsRaw(t *testing.T) {
	svc, st := newService(t, fake.New())
	svc.Secrets = []string{"opencodeserverpassword"}
	raw := []byte(`{"action":"shell","id":"per_1","resources":["curl -H opencodeserverpassword --token=abc123 https://x"],"save":"never","sessionID":"s1","source":"tool","synthetic":true}`)
	if err := svc.Ingest(ctx, provider.Event{Type: provider.PermissionAsked, SessionID: "s1", PermissionID: "per_1", Raw: raw}); err != nil {
		t.Fatal(err)
	}
	rows := rowsOf(t, st, "provider.permission.asked")
	if len(rows) != 1 {
		t.Fatalf("got %d asked rows, want 1", len(rows))
	}
	stored := string(rows[0].Payload)
	for _, forbidden := range []string{"opencodeserverpassword", "abc123"} {
		if strings.Contains(stored, forbidden) {
			t.Errorf("stored payload still contains %q: %s", forbidden, stored)
		}
	}
	for _, wanted := range []string{"shell", "[scrubbed]", "curl"} {
		if !strings.Contains(stored, wanted) {
			t.Errorf("stored payload missing %q: %s", wanted, stored)
		}
	}
}

// TestAddSecretConcurrentWithIngest is the -race proof for the scrub list: a pair
// re-mint appends to Secrets while Ingest reads it, and AddSecret must never take
// Service.mu, so a pair line cannot wait behind a provider call. After the join, one
// final Ingest carrying every added value proves each append is live.
func TestAddSecretConcurrentWithIngest(t *testing.T) {
	svc, st := newService(t, fake.New())
	const n = 8
	secret := func(i int) string { return fmt.Sprintf("pairing-secret-%02d-abcdefgh", i) }
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(2)
		go func() {
			defer wg.Done()
			svc.AddSecret(secret(i))
		}()
		go func() {
			defer wg.Done()
			if err := svc.Ingest(ctx, provider.Event{Type: provider.PermissionAsked, SessionID: "s1", PermissionID: "p1", Raw: []byte(`{"command":"true"}`)}); err != nil {
				t.Errorf("Ingest: %v", err)
			}
		}()
	}
	wg.Wait()

	all := make([]string, n)
	for i := range n {
		all[i] = secret(i)
	}
	raw := []byte(fmt.Sprintf(`{"command":%q}`, strings.Join(all, " ")))
	if err := svc.Ingest(ctx, provider.Event{Type: provider.PermissionAsked, SessionID: "s1", PermissionID: "p2", Raw: raw}); err != nil {
		t.Fatal(err)
	}
	rows := rowsOf(t, st, "provider.permission.asked")
	for _, row := range rows {
		for _, s := range all {
			if strings.Contains(string(row.Payload), s) {
				t.Errorf("a re-minted secret reached the log: %s", row.Payload)
			}
		}
	}
	if got := string(rows[len(rows)-1].Payload); !strings.Contains(got, "[scrubbed]") {
		t.Errorf("the final payload was not scrubbed: %s", got)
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

// link is one command.transitioned row: the state it wrote, its own seq and the seq it cites.
type link struct {
	state      State
	seq, cause int64
}

// links returns the transition rows of cmdID in log order.
func links(t *testing.T, st *events.Store, cmdID string) (out []link) {
	t.Helper()
	evs, err := st.Read(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range evs {
		if e.Type != transitioned || e.CorrelationID != cmdID {
			continue
		}
		var p payload
		if err := json.Unmarshal(e.Payload, &p); err != nil {
			t.Fatal(err)
		}
		out = append(out, link{p.State, e.Seq, e.CausationID})
	}
	return out
}

// Approve's rows form a chain: REQUESTED cites the permission.asked row, every later row
// the command's previous one, including the rows written after the provider call.
func TestApproveCausationChain(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(*fake.Fake)
		want  []State
	}{
		{"acknowledged", func(*fake.Fake) {}, []State{Requested, Accepted, Dispatched, Acknowledged}},
		{"rejected by the log", func(f *fake.Fake) {}, []State{Requested, Rejected}},
		{"rejected by the provider", func(f *fake.Fake) { f.ResolveExternally("p1") }, []State{Requested, Accepted, Dispatched, Rejected}},
		{"failed by the provider", func(f *fake.Fake) {
			f.OnReply = func(fake.Call) ([]provider.Event, error) { return nil, errors.New("boom") }
		}, []State{Requested, Accepted, Dispatched, Failed}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := fake.New()
			svc, st := newService(t, f)
			f.Ask("s1", "p1")
			// an earlier row keeps the asked seq from being 1 by coincidence
			if err := svc.Ingest(ctx, provider.Event{Type: provider.SessionStatus, SessionID: "s2", Raw: []byte(`{"status":{"type":"busy"}}`)}); err != nil {
				t.Fatal(err)
			}
			if err := svc.Ingest(ctx, provider.Event{Type: provider.PermissionAsked, SessionID: "s1", PermissionID: "p1"}); err != nil {
				t.Fatal(err)
			}
			if tc.name == "rejected by the log" { // the log already holds a reply for p1
				if err := svc.Ingest(ctx, provider.Event{Type: provider.PermissionReplied, SessionID: "s1", PermissionID: "p1"}); err != nil {
					t.Fatal(err)
				}
			}
			asked, ok, err := st.FindByPermission(ctx, "provider.permission.asked", "p1")
			if err != nil || !ok || asked.Seq != 2 {
				t.Fatalf("asked row %+v ok=%v err=%v, want seq 2", asked, ok, err)
			}
			tc.setup(f)
			id, err := svc.Approve(ctx, "p1", provider.Once)
			if err != nil {
				t.Fatal(err)
			}
			got := links(t, st, id)
			if len(got) != len(tc.want) {
				t.Fatalf("rows %+v, want states %v", got, tc.want)
			}
			prev := asked.Seq
			for i, l := range got {
				if l.state != tc.want[i] || l.cause != prev {
					t.Fatalf("row %d = %+v, want state %s citing seq %d\nall rows %+v", i, l, tc.want[i], prev, got)
				}
				prev = l.seq
			}
		})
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
		t.Fatalf("session %q project %q; want s1 and no project (first row: no provider row to resolve a project from yet)", evs[0].SessionID, evs[0].ProjectID)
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

// opIDRe is the operation id of a node.prompt / node.abort row and of the node.error it leads to.
var opIDRe = regexp.MustCompile(`^op-[0-9a-f]{16}$`)

// rowsOf returns the rows of one type, in seq order.
func rowsOf(t *testing.T, st *events.Store, typ string) (out []events.Event) {
	t.Helper()
	evs, err := st.Read(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range evs {
		if e.Type == typ {
			out = append(out, e)
		}
	}
	return out
}

// byCorr is the lookup ix_corr serves, as a filter over the whole log: every row of one
// correlation id, in ascending seq. (There is no Store.ByCorrelation until p1-command-trace.)
func byCorr(t *testing.T, st *events.Store, corr string) (out []events.Event) {
	t.Helper()
	evs, err := st.Read(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range evs {
		if e.CorrelationID == corr {
			out = append(out, e)
		}
	}
	return out
}

// Each Prompt gets its own operation id, stored as the correlation id of its node.prompt row,
// which has no cause and an unchanged payload.
func TestPromptOpID(t *testing.T) {
	f := fake.New()
	f.OnPrompt = func(fake.Call) ([]provider.Event, error) { return nil, nil }
	svc, st := newService(t, f)
	for _, text := range []string{"one", "two"} {
		if err := svc.Prompt(ctx, "s1", text); err != nil {
			t.Fatal(err)
		}
	}
	rows := rowsOf(t, st, "node.prompt")
	if len(rows) != 2 {
		t.Fatalf("%d node.prompt rows, want 2", len(rows))
	}
	for i, r := range rows {
		if !opIDRe.MatchString(r.CorrelationID) || r.CausationID != 0 {
			t.Fatalf("node.prompt seq %d corr %q cause %d, want an op- id and NULL cause", r.Seq, r.CorrelationID, r.CausationID)
		}
		if want := fmt.Sprintf(`{"session_id":"s1","text":%q}`, []string{"one", "two"}[i]); string(r.Payload) != want {
			t.Fatalf("payload %s, want %s unchanged", r.Payload, want)
		}
	}
	if rows[0].CorrelationID == rows[1].CorrelationID {
		t.Fatalf("two prompts share the op id %q", rows[0].CorrelationID)
	}
}

// A failed SendPrompt records node.error under the SAME op id as its node.prompt, citing it; the
// next prompt starts a new operation. A lookup by that id returns both rows in ascending seq.
func TestPromptFailureSharesOpID(t *testing.T) {
	f := fake.New()
	f.OnPrompt = func(fake.Call) ([]provider.Event, error) { return nil, errors.New("boom") }
	svc, st := newService(t, f)
	for range 2 {
		if err := svc.Prompt(ctx, "s1", "hi"); !errors.Is(err, ErrProvider) {
			t.Fatalf("got %v, want ErrProvider", err)
		}
	}
	prompts, errs := rowsOf(t, st, "node.prompt"), rowsOf(t, st, "node.error")
	if len(prompts) != 2 || len(errs) != 2 {
		t.Fatalf("%d node.prompt and %d node.error rows, want 2 and 2", len(prompts), len(errs))
	}
	for i, p := range prompts {
		e := errs[i]
		if !opIDRe.MatchString(e.CorrelationID) || e.CorrelationID != p.CorrelationID {
			t.Fatalf("node.error corr %q, want the node.prompt op id %q", e.CorrelationID, p.CorrelationID)
		}
		if e.CausationID != p.Seq {
			t.Fatalf("node.error cites seq %d, want the node.prompt row, seq %d", e.CausationID, p.Seq)
		}
		if got := byCorr(t, st, p.CorrelationID); len(got) != 2 || got[0].Seq != p.Seq || got[1].Seq != e.Seq {
			t.Fatalf("rows of %s: %+v, want node.prompt seq %d then node.error seq %d", p.CorrelationID, got, p.Seq, e.Seq)
		}
	}
	if prompts[0].CorrelationID == prompts[1].CorrelationID {
		t.Fatalf("two failing prompts share the op id %q", prompts[0].CorrelationID)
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

// abortSeq is the seq of the node.abort row written after head; it fails unless there is exactly one.
func abortSeq(t *testing.T, st *events.Store, head int64) (seq int64) {
	t.Helper()
	evs, err := st.Read(ctx, head)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range evs {
		if e.Type == "node.abort" {
			seq, n = e.Seq, n+1
		}
	}
	if n != 1 {
		t.Fatalf("%d node.abort rows after seq %d, want exactly 1", n, head)
	}
	return seq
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
	// when the provider was called, node.abort and CANCELLED were already in the log, in that order
	if len(atAbort) != before+2 || !reflect.DeepEqual(atAbort[before:], []string{"node.abort", "command.transitioned"}) {
		t.Fatalf("log at provider Abort: %v (before: %d)", atAbort, before)
	}
	last, _, _ := st.Latest(ctx, id)
	var pl payload
	json.Unmarshal(last.Payload, &pl)
	if pl.State != Cancelled || pl.Reason != "aborted" {
		t.Fatalf("command %+v, want CANCELLED aborted", pl)
	}
	wantCites(t, id, newRows(links(t, st, id), int64(before)), abortSeq(t, st, int64(before)), []State{Cancelled})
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

// Each Abort gets its own operation id on its node.abort row (NULL cause, payload unchanged); the
// CANCELLED rows it writes keep the command id as their correlation.
func TestAbortOpID(t *testing.T) {
	f := fake.New()
	svc, st := newService(t, f)
	id := ackCommand(t, svc, f)
	for range 2 { // the first cancels the open command, the second has none
		if err := svc.Abort(ctx, "s1"); err != nil {
			t.Fatal(err)
		}
	}
	rows := rowsOf(t, st, "node.abort")
	if len(rows) != 2 {
		t.Fatalf("%d node.abort rows, want 2", len(rows))
	}
	for _, r := range rows {
		if !opIDRe.MatchString(r.CorrelationID) || r.CausationID != 0 || string(r.Payload) != `{"session_id":"s1"}` {
			t.Fatalf("node.abort seq %d corr %q cause %d payload %s, want an op- id, NULL cause and the unchanged payload", r.Seq, r.CorrelationID, r.CausationID, r.Payload)
		}
	}
	if rows[0].CorrelationID == rows[1].CorrelationID {
		t.Fatalf("two aborts share the op id %q", rows[0].CorrelationID)
	}
	if got := byCorr(t, st, rows[0].CorrelationID); len(got) != 1 {
		t.Fatalf("rows of %s: %+v, want only its node.abort (CANCELLED keeps the command id)", rows[0].CorrelationID, got)
	}
	if last, _, _ := st.Latest(ctx, id); last.CorrelationID != id || last.CausationID != rows[0].Seq {
		t.Fatalf("CANCELLED corr %q cites %d, want %q citing the node.abort row, seq %d", last.CorrelationID, last.CausationID, id, rows[0].Seq)
	}
}

// A provider Abort failure after the commit records node.error under the op id of that node.abort
// row, citing it (not the CANCELLED row written after it).
func TestAbortProviderFailureSharesOpID(t *testing.T) {
	f := fake.New()
	boom := errors.New("boom")
	svc, st := newService(t, abortProbe{Fake: f, err: boom})
	ackCommand(t, svc, f)
	if err := svc.Abort(ctx, "s1"); !errors.Is(err, ErrProvider) || !errors.Is(err, boom) {
		t.Fatalf("got %v, want ErrProvider wrapping boom", err)
	}
	aborts, errs := rowsOf(t, st, "node.abort"), rowsOf(t, st, "node.error")
	if len(aborts) != 1 || len(errs) != 1 {
		t.Fatalf("%d node.abort and %d node.error rows, want 1 and 1", len(aborts), len(errs))
	}
	a, e := aborts[0], errs[0]
	if !opIDRe.MatchString(e.CorrelationID) || e.CorrelationID != a.CorrelationID {
		t.Fatalf("node.error corr %q, want the node.abort op id %q", e.CorrelationID, a.CorrelationID)
	}
	if e.CausationID != a.Seq {
		t.Fatalf("node.error cites seq %d, want the node.abort row, seq %d", e.CausationID, a.Seq)
	}
	if got := byCorr(t, st, a.CorrelationID); len(got) != 2 || got[0].Seq != a.Seq || got[1].Seq != e.Seq {
		t.Fatalf("rows of %s: %+v, want node.abort seq %d then node.error seq %d", a.CorrelationID, got, a.Seq, e.Seq)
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
	return crashThroughKeyed(t, svc, f, pid, "", chain...)
}

// crashThroughKeyed is crashThrough with key written on the FIRST row of the chain, as ApproveKeyed
// writes it on REQUESTED: start the chain at Requested, because the audit rejects a key anywhere
// else. key "" writes none.
func crashThroughKeyed(t *testing.T, svc *Service, f *fake.Fake, pid, key string, chain ...State) string {
	t.Helper()
	f.Ask("s1", pid)
	if err := svc.Ingest(ctx, provider.Event{Type: provider.PermissionAsked, SessionID: "s1", PermissionID: pid}); err != nil {
		t.Fatal(err)
	}
	id := "cmd-" + pid
	stepChain(t, svc, &cmd{payload: payload{CommandID: id, Kind: kind, PermissionID: pid, Reply: provider.Once}, session: "s1"}, key, chain)
	return id
}

// stepAll walks c through chain as Approve does: the first row cites the permission.asked
// row of its permission (read outside a transaction), each later one the previous row.
func stepAll(t *testing.T, svc *Service, c *cmd, chain []State) {
	t.Helper()
	stepChain(t, svc, c, "", chain)
}

// stepChain is stepAll writing key (when not "") on the first row only, through mod.
func stepChain(t *testing.T, svc *Service, c *cmd, key string, chain []State) {
	t.Helper()
	asked, ok, err := svc.store.FindByPermission(ctx, "provider.permission.asked", c.PermissionID)
	if err != nil || !ok {
		t.Fatalf("no permission.asked row for %s: ok=%v err=%v", c.PermissionID, ok, err)
	}
	cause := asked.Seq
	for i, to := range chain {
		var mod func(*payload)
		if i == 0 && key != "" {
			mod = func(p *payload) { p.IdempotencyKey = key }
		}
		if err := svc.step(ctx, nil, c, to, cause, mod); err != nil {
			t.Fatal(err)
		}
		cause = c.lastSeq
	}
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
func (s slowTruth) SessionErrors(c context.Context, _ []string) (map[string]json.RawMessage, error) {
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

// The session ended with an error while the Node was down: the idle default would call
// it SUCCEEDED, so recovery asks for the newest message's error and fails the command.
func TestRecoveryErroredSessionFails(t *testing.T) {
	abort := provider.Event{Type: provider.SessionError, SessionID: "s1",
		Raw: []byte(`{"error":{"name":"MessageAbortedError","data":{"message":"Aborted"}}}`)}
	t.Run("errored idle session ends FAILED", func(t *testing.T) {
		f := fake.New()
		svc, st := newService(t, f)
		id := crashThrough(t, svc, f, "p1", Requested, Accepted, Dispatched)
		f.ResolveExternally("p1")
		f.Emit(abort)
		idleAt(f, "s1")
		if err := svc.RunRecovery(ctx); err != nil {
			t.Fatal(err)
		}
		wantTrail(t, st, id, Requested, Accepted, Dispatched, Acknowledged, Failed)
		if p := latestPayload(t, st, id); p.ErrorCode != "provider_error" || p.ErrorMessage != "Aborted" {
			t.Fatalf("FAILED payload %+v, want provider_error/Aborted", p)
		}
	})
	t.Run("clean newest message still succeeds", func(t *testing.T) {
		f := fake.New()
		svc, st := newService(t, f)
		id := crashThrough(t, svc, f, "p1", Requested, Accepted, Dispatched)
		f.ResolveExternally("p1")
		idleAt(f, "s1")
		if err := svc.RunRecovery(ctx); err != nil {
			t.Fatal(err)
		}
		wantTrail(t, st, id, Requested, Accepted, Dispatched, Acknowledged, Executing, Succeeded)
	})
	t.Run("error query failure writes nothing", func(t *testing.T) {
		f := fake.New()
		boom := errors.New("messages 500")
		f.SessionErrorsErr = boom
		svc, st := newService(t, f)
		crashThrough(t, svc, f, "p1", Requested, Accepted, Dispatched)
		f.ResolveExternally("p1")
		idleAt(f, "s1")
		check := noWrite(t, st)
		if err := svc.RunRecovery(ctx); !errors.Is(err, boom) {
			t.Fatalf("RunRecovery = %v, want the query error", err)
		}
		check()
	})
	t.Run("busy session issues no error query", func(t *testing.T) {
		f := fake.New()
		f.SessionErrorsErr = errors.New("must not be asked")
		svc, st := newService(t, f)
		id := crashThrough(t, svc, f, "p1", Requested, Accepted, Dispatched)
		f.ResolveExternally("p1")
		f.Emit(statusEvent("s1", "busy"))
		if err := svc.RunRecovery(ctx); err != nil {
			t.Fatal(err)
		}
		wantTrail(t, st, id, Requested, Accepted, Dispatched, Acknowledged)
	})
	t.Run("unresolved permission still wins", func(t *testing.T) {
		f := fake.New()
		svc, st := newService(t, f)
		id := crashThrough(t, svc, f, "p1", Requested, Accepted, Dispatched)
		f.Emit(abort)
		if err := svc.RunRecovery(ctx); err != nil {
			t.Fatal(err)
		}
		wantTrail(t, st, id, Requested, Accepted, Dispatched, Failed)
		if p := latestPayload(t, st, id); p.ErrorCode != "recovery_interrupted" {
			t.Fatalf("FAILED payload %+v", p)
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

// afterRecoveryCommit is the per-command seam nodeapp stops a run at, so it must run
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

// Ingestion scrubs a provider.permission.asked payload at the one place that writes the row
// (Service.Ingest's early-return branch). The whole value of that scrubber rests on it being
// the only writer: a second branch that named the ask type without routing through scrub
// would reopen the leak an append-only log makes unrecoverable. So the rule is checked
// instead of trusted — a file in package commands that names the ask type must also call
// scrub.
//
// Like TestOnlyCommandsAppendsTransitions this guards a future regression, NOT the current
// code: it is file-granular, so a writer that assembled the type from pieces, or reached
// SQLite without the constant, would slip past. `_test.go` files are skipped: fixtures
// legitimately write rows.
func TestPermissionAskedIsScrubbedWhereverItIsNamed(t *testing.T) {
	// Concatenated, as in the guard above, so this file cannot match itself.
	typ, call := "provider."+"PermissionAsked", "scrub("
	root := filepath.Join("..", "..")
	named, unscrubbed := 0, []string{}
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
		if pkgOf(src) != "commands" || !strings.Contains(src, typ) {
			return nil
		}
		named++
		if !strings.Contains(src, call) {
			rel, _ := filepath.Rel(root, path)
			unscrubbed = append(unscrubbed, filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// Without a known namer the scan found, this guard could be passing on nothing.
	if named == 0 {
		t.Fatalf("no file in package commands names %s under %s: the scan root is wrong, so this proves nothing", typ, root)
	}
	if len(unscrubbed) != 0 {
		t.Fatalf("a commands file names %s without calling scrub, so its payload can reach the append-only log unscrubbed:\n  %s",
			typ, strings.Join(unscrubbed, "\n  "))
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

// Abort writes node.abort and CANCELLED in one transaction: a fault after the writes and
// before the commit leaves neither row and no provider call, and a clean run adds exactly
// those two rows, adjacent, the CANCELLED one citing node.abort. Changed() cannot show a
// second commit (both land before it is read), so the fault subtest is what pins "one commit".
func TestAbortIsAtomic(t *testing.T) {
	t.Run("fault before commit leaves nothing", func(t *testing.T) {
		f := fake.New()
		svc, st := newService(t, f)
		id := ackCommand(t, svc, f)
		before, calls := types(t, st), len(f.Calls)
		woken := st.Changed()
		boom := errors.New("fault before commit")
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
	t.Run("node.abort then CANCELLED citing it", func(t *testing.T) {
		f := fake.New()
		svc, st := newService(t, f)
		id := ackCommand(t, svc, f)
		head, err := st.Head(ctx)
		if err != nil {
			t.Fatal(err)
		}
		woken := st.Changed()
		if err := svc.Abort(ctx, "s1"); err != nil {
			t.Fatal(err)
		}
		evs, _ := st.ReadN(ctx, head, 10)
		if len(evs) != 2 || evs[0].Type != "node.abort" || evs[1].Type != "command.transitioned" || evs[1].Seq != evs[0].Seq+1 {
			t.Fatalf("Abort appended %+v, want node.abort then CANCELLED, adjacent", evs)
		}
		wantCites(t, id, newRows(links(t, st, id), head), evs[0].Seq, []State{Cancelled})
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
	stepAll(t, svc, &cmd{payload: payload{CommandID: id, Kind: kind, PermissionID: pid, Reply: provider.Once}, session: sid}, chain)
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

// Abort records node.abort, then cancels every open command citing it, in one commit; the
// provider is called once, only after that commit.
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
	want := []string{"node.abort", "command.transitioned:CANCELLED", "command.transitioned:CANCELLED"}
	wantRows(t, atAbort, want...)
	wantRows(t, delta(t, st, head), want...)
	if aborts != 1 || !isClosed(woken) {
		t.Fatalf("provider Abort called %d times (want 1), Changed woken %v", aborts, isClosed(woken))
	}
	a := abortSeq(t, st, head)
	for _, id := range []string{cA, cB} {
		wantState(t, st, id, Cancelled)
		if p := latestPayload(t, st, id); p.Reason != "aborted" {
			t.Fatalf("command %s reason %q, want aborted", id, p.Reason)
		}
		wantCites(t, id, newRows(links(t, st, id), head), a, []State{Cancelled}) // each cites node.abort, not the row before
	}
}

// The fault hook runs after node.abort and both CANCELLED writes and before the commit, so
// a fault there leaves none of the three rows and no provider call.
func TestAbortFaultTwoCommandsRollsBack(t *testing.T) {
	f := fake.New()
	svc, st := newService(t, f)
	cA := seedCmd(t, svc, "s1", "pA", toExec...)
	cB := seedCmd(t, svc, "s1", "pB", toAck...)
	before, calls := types(t, st), len(f.Calls)
	woken := st.Changed()
	boom := errors.New("fault after all writes, before commit")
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

const sqliteBusy = 5 // SQLITE_BUSY primary result code; extended codes keep it in the low byte

// The fault hook has to fire while Abort's transaction holds the write lock: node.abort is
// written and nothing is committed yet. A write from a second connection to the same file meets
// SQLITE_BUSY exactly then, so a hook placed ahead of the first write, or after the commit, fails
// here; the rollback tests alone cannot tell, because a fault before any write leaves the same log.
func TestAbortFaultFiresWhileTheTransactionHoldsTheWriteLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log.db")
	st, err := events.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	other, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { other.Close() })
	svc := New(st, fake.New(), func() time.Time { return time.Unix(0, 0) })
	probed := errors.New("the fault hook never ran")
	svc.injectFault = func() error {
		_, probed = other.ExecContext(ctx, `INSERT INTO events(ts,type,payload) VALUES('t','node.abort','{}')`)
		return errors.New("stop")
	}
	svc.Abort(ctx, "s1")
	var se *sqlite.Error
	if !errors.As(probed, &se) || se.Code()&0xff != sqliteBusy {
		t.Fatalf("a write beside Abort's open transaction got %v, want SQLITE_BUSY (%d)", probed, sqliteBusy)
	}
}

// --- causation of Ingest and recovery rows (p1-ledger-ids A2) -----------------

// newRows returns the rows of ls written after seq head.
func newRows(ls []link, head int64) (out []link) {
	for _, l := range ls {
		if l.seq > head {
			out = append(out, l)
		}
	}
	return out
}

// wantCites requires got to be exactly the states in want, each citing seq cause.
func wantCites(t *testing.T, who string, got []link, cause int64, want []State) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s gained %+v, want states %v each citing seq %d", who, got, want, cause)
	}
	for i, l := range got {
		if l.state != want[i] || l.cause != cause {
			t.Fatalf("%s row %d = %+v, want %s citing seq %d (all new rows %+v)", who, i, l, want[i], cause, got)
		}
	}
}

// Every row Ingest writes for a provider event, the bridge rows included, cites that event's
// row; a command the event does not move gains nothing, and each REQUESTED still cites its
// own permission.asked row.
func TestIngestCausation(t *testing.T) {
	replied := func(pid string) provider.Event {
		return provider.Event{Type: provider.PermissionReplied, SessionID: "s1", PermissionID: pid}
	}
	errEv := provider.Event{Type: provider.SessionError, SessionID: "s1", Raw: []byte(`{"error":{"data":{"message":"boom"}}}`)}
	seed := func(chains ...[]State) func(*testing.T, *Service, *fake.Fake) []string {
		return func(t *testing.T, svc *Service, _ *fake.Fake) (ids []string) {
			for i, chain := range chains {
				ids = append(ids, seedCmd(t, svc, "s1", fmt.Sprintf("p%d", i), chain...))
			}
			return ids
		}
	}
	for _, tc := range []struct {
		name string
		seed func(*testing.T, *Service, *fake.Fake) []string
		ev   provider.Event
		want [][]State // per seeded command: the rows this event adds
	}{
		{"replied matches by permission id", func(t *testing.T, svc *Service, f *fake.Fake) (ids []string) {
			f.OnReply = func(fake.Call) ([]provider.Event, error) { return nil, nil }
			for _, pid := range []string{"p0", "p1"} {
				if err := svc.Ingest(ctx, provider.Event{Type: provider.PermissionAsked, SessionID: "s1", PermissionID: pid}); err != nil {
					t.Fatal(err)
				}
			}
			for _, pid := range []string{"p0", "p1"} { // A approved first, then B, through the real Approve
				id, err := svc.Approve(ctx, pid, provider.Once)
				if err != nil {
					t.Fatal(err)
				}
				ids = append(ids, id)
			}
			return ids
		}, replied("p0"), [][]State{{Executing}, nil}},
		{"a foreign replied adds no command row", seed(toAck), replied("other"), [][]State{nil}},
		{"idle bridges EXECUTING then SUCCEEDED", seed(toAck), statusEvent("s1", "idle"), [][]State{{Executing, Succeeded}}},
		{"idle completes several commands", seed(toExec, toAck), statusEvent("s1", "idle"),
			[][]State{{Succeeded}, {Executing, Succeeded}}},
		{"a repeated idle adds no command row", func(t *testing.T, svc *Service, f *fake.Fake) []string {
			ids := seed(toExec)(t, svc, f)
			if err := svc.Ingest(ctx, statusEvent("s1", "idle")); err != nil {
				t.Fatal(err)
			}
			return ids
		}, statusEvent("s1", "idle"), [][]State{nil}},
		{"session error fails every command with a FAILED edge", seed(toAck, []State{Requested, Accepted, Dispatched}), errEv,
			[][]State{{Failed}, {Failed}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := fake.New()
			svc, st := newService(t, f)
			ids := tc.seed(t, svc, f)
			for _, id := range ids { // REQUESTED cites its own permission.asked row
				asked, ok, err := st.FindByPermission(ctx, "provider.permission.asked", latestPayload(t, st, id).PermissionID)
				if err != nil || !ok {
					t.Fatalf("no permission.asked row for %s: ok=%v err=%v", id, ok, err)
				}
				if first := links(t, st, id)[0]; first.state != Requested || first.cause != asked.Seq {
					t.Fatalf("%s first row %+v, want REQUESTED citing its asked seq %d", id, first, asked.Seq)
				}
			}
			head, err := st.Head(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if err := svc.Ingest(ctx, tc.ev); err != nil {
				t.Fatal(err)
			}
			evs, err := st.Read(ctx, head)
			if err != nil || len(evs) == 0 || evs[0].Type != "provider."+tc.ev.Type {
				t.Fatalf("rows %+v err %v, want the provider event first", evs, err)
			}
			trigger, rows := evs[0].Seq, 1
			for i, id := range ids {
				got := newRows(links(t, st, id), head)
				wantCites(t, id, got, trigger, tc.want[i])
				rows += len(got)
			}
			if len(evs) != rows {
				t.Fatalf("this Ingest wrote %d rows, want the event and %d transitions", len(evs), rows-1)
			}
		})
	}
}

// Recovery cites the stranded DISPATCHED row of each command it settles, not the newest row
// of the log: a second stranded command written after the first tells them apart.
func TestRecoveryCausation(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(*fake.Fake)
		want  []State // what p1 gains; p2 is never resolved, so it always fails
	}{
		{"resolved and idle: bridge, EXECUTING, SUCCEEDED", func(f *fake.Fake) { f.ResolveExternally("p1"); idleAt(f, "s1") },
			[]State{Acknowledged, Executing, Succeeded}},
		{"resolved and busy: only the bridge", func(f *fake.Fake) { f.ResolveExternally("p1") }, []State{Acknowledged}},
		{"unresolved: recovery_interrupted", func(*fake.Fake) {}, []State{Failed}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := fake.New()
			svc, st := newService(t, f)
			id1 := crashThrough(t, svc, f, "p1", Requested, Accepted, Dispatched)
			id2 := crashThrough(t, svc, f, "p2", Requested, Accepted, Dispatched)
			tc.setup(f)
			head, err := st.Head(ctx)
			if err != nil {
				t.Fatal(err)
			}
			d1, d2 := links(t, st, id1)[2].seq, links(t, st, id2)[2].seq // the DISPATCHED rows
			if d1 >= d2 || d1 == head {
				t.Fatalf("DISPATCHED rows %d, %d (head %d): the first must not be the newest row", d1, d2, head)
			}
			if err := svc.RunRecovery(ctx); err != nil {
				t.Fatal(err)
			}
			wantCites(t, id1, newRows(links(t, st, id1), head), d1, tc.want)
			wantCites(t, id2, newRows(links(t, st, id2), head), d2, []State{Failed})
		})
	}
}

// One session through every path that writes a command row (Approve, Ingest replied, idle and
// error, recovery, Abort) leaves rows that each cite an earlier one, and every CANCELLED row
// cites a node.abort row. The loop is read straight from the log, independent of the audit, and
// the states seen guard it against running over nothing.
func TestCausationInvariantAllPaths(t *testing.T) {
	f := fake.New()
	svc, st := newService(t, f)
	asked := func(pid string) {
		t.Helper()
		if err := svc.Ingest(ctx, provider.Event{Type: provider.PermissionAsked, SessionID: "s1", PermissionID: pid}); err != nil {
			t.Fatal(err)
		}
	}
	approve := func(pid string) {
		t.Helper()
		if _, err := svc.Approve(ctx, pid, provider.Once); err != nil {
			t.Fatal(err)
		}
	}
	ingest := func(ev provider.Event) {
		t.Helper()
		if err := svc.Ingest(ctx, ev); err != nil {
			t.Fatal(err)
		}
	}
	asked("pA") // Approve, then Ingest replied and idle
	approve("pA")
	ingest(provider.Event{Type: provider.PermissionReplied, SessionID: "s1", PermissionID: "pA"})
	ingest(statusEvent("s1", "idle"))
	approve("pA") // the log already settles it: REJECTED before the provider
	asked("pB")   // the provider answers ErrAlreadyResolved: REJECTED after it
	f.ResolveExternally("pB")
	approve("pB")
	asked("pC") // Ingest session.error
	approve("pC")
	ingest(provider.Event{Type: provider.SessionError, SessionID: "s1", Raw: []byte(`{"error":{"data":{"message":"boom"}}}`)})
	crashThrough(t, svc, f, "pD", Requested, Accepted, Dispatched) // recovery: unresolved fails
	crashThrough(t, svc, f, "pE", Requested, Accepted, Dispatched) // recovery: resolved and idle completes
	f.ResolveExternally("pE")
	idleAt(f, "s1")
	if err := svc.RunRecovery(ctx); err != nil {
		t.Fatal(err)
	}
	crashThrough(t, svc, f, "pF", Requested, Accepted, Dispatched, Acknowledged) // Abort cancels two open commands
	crashThrough(t, svc, f, "pG", Requested, Accepted, Dispatched, Acknowledged, Executing)
	if err := svc.Abort(ctx, "s1"); err != nil {
		t.Fatal(err)
	}
	evs, err := st.Read(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	typeAt := map[int64]string{}
	for _, e := range evs {
		typeAt[e.Seq] = e.Type
	}
	seen := map[State]bool{}
	for _, e := range evs {
		if e.Type != transitioned {
			continue
		}
		var p payload
		if err := json.Unmarshal(e.Payload, &p); err != nil {
			t.Fatal(err)
		}
		seen[p.State] = true
		if e.CausationID <= 0 || e.CausationID >= e.Seq {
			t.Errorf("seq %d %s %s cites %d, want 0 < cause < seq", e.Seq, e.CorrelationID, p.State, e.CausationID)
		}
		if p.State == Cancelled && typeAt[e.CausationID] != "node.abort" {
			t.Errorf("seq %d %s CANCELLED cites seq %d (%s), want a node.abort row", e.Seq, e.CorrelationID, e.CausationID, typeAt[e.CausationID])
		}
	}
	for _, s := range []State{Requested, Accepted, Dispatched, Acknowledged, Executing, Succeeded, Failed, Rejected, Cancelled} {
		if !seen[s] {
			t.Errorf("no %s row written: the session did not exercise that path", s)
		}
	}
}

// Rows written before this change keep NULL ids for good: the new code reads them, cites them
// and never rewrites them, and only the rows it writes carry ids. The log is built outside
// newService, whose audit would hold the old rows to the new rule, and reopened from disk.
func TestCausationStartsAtDeploy(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	st, err := events.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	old := func(typ, corr string, p any) {
		b, _ := json.Marshal(p)
		if _, err := st.Append(ctx, nil, events.Event{TS: "t", Type: typ, SessionID: "s1", CorrelationID: corr, Payload: b}); err != nil {
			t.Fatal(err)
		}
	}
	ask := func(pid string) {
		old("provider.permission.asked", "", map[string]string{"session_id": "s1", "permission_id": pid})
	}
	row := func(id, pid string, s State) {
		old(transitioned, id, payload{CommandID: id, Kind: kind, State: s, PermissionID: pid, Reply: provider.Once})
	}
	ask("pA")                 // seq 1
	ask("pB")                 // seq 2
	for _, s := range toAck { // cmd-A seq 3-6
		row("cmd-A", "pA", s)
	}
	for _, s := range []State{Requested, Accepted, Dispatched} { // cmd-B seq 7-9, stranded
		row("cmd-B", "pB", s)
	}
	old("node.prompt", "", map[string]string{"session_id": "s1", "text": "hi"}) // seq 10
	old("node.abort", "", map[string]string{"session_id": "s1"})                // seq 11
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	st, err = events.Open(path) // the new binary opens the old database
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	before, err := st.Read(ctx, 0)
	if err != nil || len(before) != 11 {
		t.Fatalf("old log has %d rows (err %v), want 11", len(before), err)
	}
	for _, e := range before {
		if e.CausationID != 0 || e.CorrelationID != "" && e.Type != transitioned {
			t.Fatalf("seed row %+v already carries ids", e)
		}
	}
	f := fake.New()
	f.Ask("s1", "pB") // pB never got its reply: recovery fails cmd-B
	svc := New(st, f, func() time.Time { return time.Unix(0, 0) })
	if err := svc.RunRecovery(ctx); err != nil {
		t.Fatal(err)
	}
	if err := svc.Ingest(ctx, statusEvent("s1", "idle")); err != nil { // completes cmd-A
		t.Fatal(err)
	}
	idA, err := svc.Approve(ctx, "pA", provider.Once) // settled by the log: REJECTED, citing the old asked row
	if err != nil {
		t.Fatal(err)
	}

	after, err := st.Read(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(after[:len(before)], before) {
		t.Fatalf("old rows changed:\n now %+v\n was %+v", after[:len(before)], before)
	}
	idle := after[len(before)+1] // [FAILED(cmd-B), idle, EXECUTING, SUCCEEDED, REQUESTED, REJECTED]
	if idle.Type != "provider.session.status" || idle.CausationID != 0 {
		t.Fatalf("seq %d %s cites %d, want the idle event with no ids", idle.Seq, idle.Type, idle.CausationID)
	}
	wantCites(t, "cmd-B", newRows(links(t, st, "cmd-B"), 11), 9, []State{Failed}) // the old DISPATCHED row
	wantCites(t, "cmd-A", newRows(links(t, st, "cmd-A"), 11), idle.Seq, []State{Executing, Succeeded})
	got := links(t, st, idA)
	if len(got) != 2 || got[0] != (link{Requested, got[0].seq, 1}) || got[1] != (link{Rejected, got[1].seq, got[0].seq}) {
		t.Fatalf("approve rows %+v, want REQUESTED citing the old asked row 1 then REJECTED citing it", got)
	}
	if n := len(after) - len(before); n != 6 {
		t.Fatalf("%d new rows, want exactly 6", n)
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
func (d *deadlines) SessionErrors(c context.Context, sids []string) (map[string]json.RawMessage, error) {
	d.rec("SessionErrors", c)
	return d.Fake.SessionErrors(c, sids)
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
	idleAt(d.Fake, "s1") // only a session that is not busy is asked for errors
	if err := svc.RunRecovery(ctx); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"UnresolvedPermissions", "SessionStatusMap", "SessionErrors"} {
		d.wantWindow(t, name, 9*time.Second, 10*time.Second) // RecoveryTimeout, not ProviderTimeout
	}
}

// --- idempotency keys (p1-idempotency, batch A2a) ----------------------------

// noWrite snapshots the whole log (head, row count) and the Changed channel; the returned func
// fails t when anything was written since or a waiter woke.
func noWrite(t *testing.T, st *events.Store) func() {
	t.Helper()
	head, err := st.Head(ctx)
	if err != nil {
		t.Fatal(err)
	}
	all, err := st.Read(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	woken := st.Changed()
	return func() {
		t.Helper()
		h, _ := st.Head(ctx)
		now, _ := st.Read(ctx, 0)
		if h != head || len(now) != len(all) {
			t.Fatalf("the call wrote rows: head %d -> %d, rows %d -> %d", head, h, len(all), len(now))
		}
		if isClosed(woken) {
			t.Fatal("the call woke a Changed waiter")
		}
	}
}

// keyHolders lists every row whose payload carries idempotency_key (even an empty one), in log
// order, as "type[:state]=key".
func keyHolders(t *testing.T, st *events.Store) (out []string) {
	t.Helper()
	evs, err := st.Read(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range evs {
		var p struct {
			Key   *string `json:"idempotency_key"`
			State State   `json:"state"`
		}
		if err := json.Unmarshal(e.Payload, &p); err != nil {
			t.Fatal(err)
		}
		if p.Key == nil {
			continue
		}
		row := e.Type
		if e.Type == transitioned {
			row += ":" + string(p.State)
		}
		out = append(out, row+"="+*p.Key)
	}
	return out
}

func wantKeyHolders(t *testing.T, st *events.Store, want ...string) {
	t.Helper()
	if got := keyHolders(t, st); !reflect.DeepEqual(got, want) {
		t.Fatalf("rows carrying idempotency_key\n got %v\nwant %v", got, want)
	}
}

// A key lives on an operation's first row and nowhere else, whichever writer adds the later
// rows: step clears it before mod, so a row loaded from the log never re-emits it.
func TestKeyedCommandEveryWriter(t *testing.T) {
	const first = "command.transitioned:"
	t.Run("ingest SUCCEEDED", func(t *testing.T) {
		f := fake.New()
		svc, st := newService(t, f)
		id := crashThroughKeyed(t, svc, f, "p1", "K1", toAck...)
		if err := svc.Ingest(ctx, statusEvent("s1", "idle")); err != nil {
			t.Fatal(err)
		}
		wantTrail(t, st, id, Requested, Accepted, Dispatched, Acknowledged, Executing, Succeeded)
		wantKeyHolders(t, st, first+"REQUESTED=K1")
	})
	t.Run("ingest session.error FAILED", func(t *testing.T) {
		f := fake.New()
		svc, st := newService(t, f)
		id := crashThroughKeyed(t, svc, f, "p1", "K1", toAck...)
		boom := provider.Event{Type: provider.SessionError, SessionID: "s1", Raw: []byte(`{"error":{"data":{"message":"boom"}}}`)}
		if err := svc.Ingest(ctx, boom); err != nil {
			t.Fatal(err)
		}
		wantTrail(t, st, id, Requested, Accepted, Dispatched, Acknowledged, Failed)
		wantKeyHolders(t, st, first+"REQUESTED=K1")
	})
	t.Run("recovery interrupted", func(t *testing.T) {
		f := fake.New()
		svc, st := newService(t, f)
		id := crashThroughKeyed(t, svc, f, "p1", "K1", Requested, Accepted, Dispatched)
		if err := svc.RunRecovery(ctx); err != nil {
			t.Fatal(err)
		}
		wantTrail(t, st, id, Requested, Accepted, Dispatched, Failed)
		wantKeyHolders(t, st, first+"REQUESTED=K1")
	})
	t.Run("recovery idle", func(t *testing.T) {
		f := fake.New()
		svc, st := newService(t, f)
		id := crashThroughKeyed(t, svc, f, "p1", "K1", Requested, Accepted, Dispatched)
		f.ResolveExternally("p1")
		idleAt(f, "s1")
		if err := svc.RunRecovery(ctx); err != nil {
			t.Fatal(err)
		}
		wantTrail(t, st, id, Requested, Accepted, Dispatched, Acknowledged, Executing, Succeeded)
		wantKeyHolders(t, st, first+"REQUESTED=K1")
	})
	t.Run("keyless Abort cancels a keyed command", func(t *testing.T) {
		f := fake.New()
		svc, st := newService(t, f)
		id := crashThroughKeyed(t, svc, f, "p1", "K1", Requested)
		if err := svc.Abort(ctx, "s1"); err != nil {
			t.Fatal(err)
		}
		wantTrail(t, st, id, Requested, Cancelled)
		wantKeyHolders(t, st, first+"REQUESTED=K1")
	})
	t.Run("keyed abort over keyed command", func(t *testing.T) { // the key lands on node.abort, never on CANCELLED
		f := fake.New()
		svc, st := newService(t, f)
		id := crashThroughKeyed(t, svc, f, "p1", "K1", Requested)
		abortKeyed(t, svc, "K2", "s1")
		wantTrail(t, st, id, Requested, Cancelled)
		wantKeyHolders(t, st, first+"REQUESTED=K1", "node.abort=K2")
	})
	t.Run("keyless command", func(t *testing.T) {
		f := fake.New()
		svc, st := newService(t, f)
		crashThrough(t, svc, f, "p1", toAck...)
		if err := svc.Ingest(ctx, statusEvent("s1", "idle")); err != nil {
			t.Fatal(err)
		}
		wantKeyHolders(t, st) // no key anywhere, not even an empty one
	})
}

func ask(t *testing.T, svc *Service, sid, pid string) {
	t.Helper()
	if err := svc.Ingest(ctx, provider.Event{Type: provider.PermissionAsked, SessionID: sid, PermissionID: pid}); err != nil {
		t.Fatal(err)
	}
}

func approveKeyed(t *testing.T, svc *Service, key, pid string, r provider.Reply) (id string, replayed bool) {
	t.Helper()
	id, replayed, err := svc.ApproveKeyed(ctx, key, pid, r)
	if err != nil {
		t.Fatalf("ApproveKeyed(%q, %q, %s): %v", key, pid, r, err)
	}
	return id, replayed
}

// quiet is a fake whose replies release no events, so a command stays where the call left it.
func quiet() *fake.Fake {
	f := fake.New()
	f.OnReply = func(fake.Call) ([]provider.Event, error) { return nil, nil }
	return f
}

const reqK1 = "command.transitioned:REQUESTED=K1"

// The same key and parameters again is the same request: no row, no provider call, the first
// command's id, replayed=true.
func TestApproveReplay(t *testing.T) {
	t.Run("exact replay", func(t *testing.T) {
		f := quiet()
		svc, st := newService(t, f)
		ask(t, svc, "s1", "p1")
		id, replayed := approveKeyed(t, svc, "K1", "p1", provider.Once)
		if replayed {
			t.Fatal("the first call reported a replay")
		}
		wantTrail(t, st, id, Requested, Accepted, Dispatched, Acknowledged)
		wantKeyHolders(t, st, reqK1)
		check := noWrite(t, st)
		id2, replayed := approveKeyed(t, svc, "K1", "p1", provider.Once)
		check()
		if id2 != id || !replayed {
			t.Fatalf("replay = (%s, %v), want (%s, true)", id2, replayed, id)
		}
		if len(f.Calls) != 1 {
			t.Fatalf("provider calls %+v, want the one reply of the first call", f.Calls)
		}
	})
	t.Run("current not frozen", func(t *testing.T) {
		f := quiet()
		svc, st := newService(t, f)
		ask(t, svc, "s1", "p1")
		id, _ := approveKeyed(t, svc, "K1", "p1", provider.Once)
		if err := svc.Ingest(ctx, provider.Event{Type: provider.PermissionReplied, SessionID: "s1", PermissionID: "p1"}); err != nil {
			t.Fatal(err)
		}
		if err := svc.Ingest(ctx, statusEvent("s1", "idle")); err != nil {
			t.Fatal(err)
		}
		wantState(t, st, id, Succeeded)
		check := noWrite(t, st)
		id2, replayed := approveKeyed(t, svc, "K1", "p1", provider.Once)
		check()
		if id2 != id || !replayed {
			t.Fatalf("replay = (%s, %v), want (%s, true)", id2, replayed, id)
		}
		wantState(t, st, id2, Succeeded) // what the caller reads next is the current state, not ACKNOWLEDGED
	})
	t.Run("long ago", func(t *testing.T) { // the lookup is the index, not a window over recent rows
		f := quiet()
		svc, st := newService(t, f)
		ask(t, svc, "s1", "p1")
		id, _ := approveKeyed(t, svc, "K1", "p1", provider.Once)
		svc.clock = time.Now
		for range 2100 {
			if err := svc.Ingest(ctx, statusEvent("s9", "busy")); err != nil {
				t.Fatal(err)
			}
		}
		check := noWrite(t, st)
		id2, replayed := approveKeyed(t, svc, "K1", "p1", provider.Once)
		check()
		if id2 != id || !replayed {
			t.Fatalf("replay = (%s, %v), want (%s, true)", id2, replayed, id)
		}
	})
}

// A key outlives the process: it lives in the log, so a new Service over the same file replays.
func TestApproveReplayAfterRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log.db")
	f := quiet()
	open := func() (*Service, *events.Store) {
		t.Helper()
		st, err := events.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { st.Close() })
		t.Cleanup(func() { auditLog(t, st) })
		return New(st, f, func() time.Time { return time.Unix(0, 0) }), st
	}
	svc, st := open()
	ask(t, svc, "s1", "p1")
	id, _ := approveKeyed(t, svc, "K1", "p1", provider.Once)
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	svc2, st2 := open()
	check := noWrite(t, st2)
	id2, replayed := approveKeyed(t, svc2, "K1", "p1", provider.Once)
	check()
	if id2 != id || !replayed || len(f.Calls) != 1 {
		t.Fatalf("replay after restart = (%s, %v) with %d provider calls, want (%s, true) and 1", id2, replayed, len(f.Calls), id)
	}
}

// The same key with another reply or another permission is a different request: it is refused
// without a row, without a provider call, and without naming the key.
func TestApproveReplayConflict(t *testing.T) {
	const key = "secret-key-77"
	for name, c := range map[string]struct {
		pid string
		r   provider.Reply
	}{"other reply": {"p1", provider.Reject}, "other permission": {"p2", provider.Once},
		"unknown permission": {"p-unknown", provider.Once}} { // the key is checked before the permission, so this is 422, not 404
		t.Run(name, func(t *testing.T) {
			f := quiet()
			svc, st := newService(t, f)
			ask(t, svc, "s1", "p1")
			ask(t, svc, "s1", "p2")
			approveKeyed(t, svc, key, "p1", provider.Once)
			check := noWrite(t, st)
			id, replayed, err := svc.ApproveKeyed(ctx, key, c.pid, c.r)
			check()
			if !errors.Is(err, ErrIdempotencyConflict) || id != "" || replayed {
				t.Fatalf("ApproveKeyed = (%q, %v, %v), want ErrIdempotencyConflict and nothing else", id, replayed, err)
			}
			if strings.Contains(err.Error(), key) {
				t.Fatalf("the error names the key: %v", err)
			}
			if len(f.Calls) != 1 {
				t.Fatalf("provider calls %+v, want only the first call's reply", f.Calls)
			}
		})
	}
}

// A key stored by another kind of operation is a conflict even when its parameters would match:
// the row's type alone decides, so the fixtures carry the permission and reply on purpose.
func TestApproveReplayConflictOtherKind(t *testing.T) {
	for _, typ := range []string{"node.prompt", "node.abort"} {
		t.Run(typ, func(t *testing.T) {
			f := quiet()
			svc, st := newService(t, f)
			ask(t, svc, "s1", "p1")
			b := `{"session_id":"s1","permission_id":"p1","reply":"once","idempotency_key":"K1"}`
			if _, err := st.Append(ctx, nil, events.Event{TS: "t", Type: typ, SessionID: "s1", CorrelationID: "op-0123456789abcdef", Payload: []byte(b)}); err != nil {
				t.Fatal(err)
			}
			check := noWrite(t, st)
			if id, replayed, err := svc.ApproveKeyed(ctx, "K1", "p1", provider.Once); !errors.Is(err, ErrIdempotencyConflict) || id != "" || replayed {
				t.Fatalf("ApproveKeyed = (%q, %v, %v), want ErrIdempotencyConflict", id, replayed, err)
			}
			check()
			if len(f.Calls) != 0 {
				t.Fatalf("provider calls %+v, want none", f.Calls)
			}
		})
	}
}

// A replay of a command that FAILED reports that outcome and retries nothing; a new key is how
// the caller asks again, and that one reaches the provider.
func TestApproveReplayFailed(t *testing.T) {
	f := fake.New()
	f.OnReply = func(fake.Call) ([]provider.Event, error) { return nil, errors.New("provider 500") }
	svc, st := newService(t, f)
	ask(t, svc, "s1", "p1")
	id, _ := approveKeyed(t, svc, "K1", "p1", provider.Once)
	wantTrail(t, st, id, Requested, Accepted, Dispatched, Failed)
	check := noWrite(t, st)
	id2, replayed := approveKeyed(t, svc, "K1", "p1", provider.Once)
	check()
	if id2 != id || !replayed || len(f.Calls) != 1 {
		t.Fatalf("replay = (%s, %v) with %d provider calls, want the FAILED (%s, true) and no retry", id2, replayed, len(f.Calls), id)
	}
	wantState(t, st, id2, Failed)
	f.OnReply = func(fake.Call) ([]provider.Event, error) { return nil, nil }
	id3, replayed := approveKeyed(t, svc, "K2", "p1", provider.Once)
	if id3 == id || replayed || len(f.Calls) != 2 {
		t.Fatalf("new key = (%s, %v) with %d provider calls, want a new command and a second reply", id3, replayed, len(f.Calls))
	}
	wantTrail(t, st, id3, Requested, Accepted, Dispatched, Acknowledged)
	wantKeyHolders(t, st, reqK1, "command.transitioned:REQUESTED=K2")
}

// A command REJECTED already_resolved replays as that same outcome, writing nothing.
func TestApproveReplayRejected(t *testing.T) {
	f := quiet()
	svc, st := newService(t, f)
	ask(t, svc, "s1", "p1")
	if _, err := svc.Approve(ctx, "p1", provider.Once); err != nil { // the live winner
		t.Fatal(err)
	}
	id, _ := approveKeyed(t, svc, "K1", "p1", provider.Once)
	wantTrail(t, st, id, Requested, Rejected)
	check := noWrite(t, st)
	id2, replayed := approveKeyed(t, svc, "K1", "p1", provider.Once)
	check()
	if id2 != id || !replayed || len(f.Calls) != 1 {
		t.Fatalf("replay = (%s, %v) with %d provider calls, want (%s, true) and the winner's single reply", id2, replayed, len(f.Calls), id)
	}
	if p := latestPayload(t, st, id); p.State != Rejected || p.Reason != "already_resolved" {
		t.Fatalf("latest %+v, want REJECTED already_resolved", p)
	}
}

// An unknown permission is a 404 that writes nothing, so it does not spend the key: the same
// key works once the permission exists.
func TestApproveUnknownPermissionKeepsKey(t *testing.T) {
	f := quiet()
	svc, st := newService(t, f)
	check := noWrite(t, st)
	if _, replayed, err := svc.ApproveKeyed(ctx, "K1", "p1", provider.Once); !errors.Is(err, ErrUnknownPermission) || replayed {
		t.Fatalf("ApproveKeyed = (%v, %v), want ErrUnknownPermission", replayed, err)
	}
	check()
	ask(t, svc, "s1", "p1")
	id, replayed := approveKeyed(t, svc, "K1", "p1", provider.Once)
	if replayed {
		t.Fatal("the first real call reported a replay")
	}
	wantTrail(t, st, id, Requested, Accepted, Dispatched, Acknowledged)
	wantKeyHolders(t, st, reqK1)
}

// gated is a provider whose ReplyPermission announces itself on entered and then blocks until
// release is closed, so a test can hold a call inside the provider.
type gated struct {
	*fake.Fake
	entered chan struct{}
	release chan struct{}
}

func (g gated) ReplyPermission(c context.Context, sid, pid string, r provider.Reply) error {
	select {
	case g.entered <- struct{}{}:
	default:
	}
	<-g.release
	return g.Fake.ReplyPermission(c, sid, pid, r)
}

// together runs f(0..n-1) on n goroutines released at the same instant and waits for all of them.
func together(n int, f func(i int)) {
	var ready, done sync.WaitGroup
	ready.Add(n)
	done.Add(n)
	start := make(chan struct{})
	for i := range n {
		go func() {
			defer done.Done()
			ready.Done() // not deferred: the barrier must open before f
			<-start
			f(i)
		}()
	}
	ready.Wait()
	close(start)
	done.Wait()
}

// Eight callers released together with one key make one command: one REQUESTED row carrying the
// key, one provider reply, one non-replay, and the same id everywhere.
func TestApproveConcurrentSameKey(t *testing.T) {
	t.Run("eight at once", func(t *testing.T) {
		f := quiet()
		var reached atomic.Int32
		svc, st := newService(t, probe{Fake: f, onReply: func() { reached.Add(1) }})
		ask(t, svc, "s1", "p1")
		const n = 8
		ids, replays, errs := make([]string, n), make([]bool, n), make([]error, n)
		together(n, func(i int) { ids[i], replays[i], errs[i] = svc.ApproveKeyed(ctx, "K1", "p1", provider.Once) })
		firsts := 0
		for i := range n {
			if errs[i] != nil || ids[i] != ids[0] {
				t.Fatalf("caller %d = (%s, %v), want the id %s and no error", i, ids[i], errs[i], ids[0])
			}
			if !replays[i] {
				firsts++
			}
		}
		if firsts != 1 || reached.Load() != 1 {
			t.Fatalf("%d non-replayed calls and %d provider replies, want exactly 1 of each", firsts, reached.Load())
		}
		wantKeyHolders(t, st, reqK1)
		wantTrail(t, st, ids[0], Requested, Accepted, Dispatched, Acknowledged)
	})
	t.Run("duplicate waits for in-flight provider call", func(t *testing.T) {
		g := gated{quiet(), make(chan struct{}, 1), make(chan struct{})}
		svc, st := newService(t, g)
		ask(t, svc, "s1", "p1")
		type res struct {
			id       string
			replayed bool
			err      error
		}
		first, second := make(chan res, 1), make(chan res, 1)
		go func() { id, r, err := svc.ApproveKeyed(ctx, "K1", "p1", provider.Once); first <- res{id, r, err} }()
		select { // the original is inside the provider, holding mu
		case <-g.entered:
		case r := <-first:
			t.Fatalf("the original returned without reaching the provider: %+v", r)
		case <-time.After(5 * time.Second):
			t.Fatal("the original never reached the provider")
		}
		go func() { id, r, err := svc.ApproveKeyed(ctx, "K1", "p1", provider.Once); second <- res{id, r, err} }()
		select {
		case r := <-second:
			t.Fatalf("the duplicate returned while the original was in the provider: %+v", r)
		case <-time.After(100 * time.Millisecond):
		}
		close(g.release)
		a, b := <-first, <-second
		if a.err != nil || b.err != nil || a.replayed || !b.replayed || a.id != b.id {
			t.Fatalf("original %+v, duplicate %+v, want the same id, the duplicate a replay, no error", a, b)
		}
		if len(g.Calls) != 1 {
			t.Fatalf("provider calls %+v, want exactly one", g.Calls)
		}
		wantKeyHolders(t, st, reqK1)
		wantTrail(t, st, a.id, Requested, Accepted, Dispatched, Acknowledged)
	})
}

// One key, two replies, released together: one wins and stores its parameters; its group replays
// the one command and the other group is refused.
func TestApproveConcurrentSameKeyDifferentParams(t *testing.T) {
	f := quiet()
	var reached atomic.Int32
	svc, st := newService(t, probe{Fake: f, onReply: func() { reached.Add(1) }})
	ask(t, svc, "s1", "p1")
	replies := []provider.Reply{provider.Once, provider.Once, provider.Once, provider.Once,
		provider.Reject, provider.Reject, provider.Reject, provider.Reject}
	ids, replays, errs := make([]string, len(replies)), make([]bool, len(replies)), make([]error, len(replies))
	together(len(replies), func(i int) { ids[i], replays[i], errs[i] = svc.ApproveKeyed(ctx, "K1", "p1", replies[i]) })
	wantKeyHolders(t, st, reqK1)
	row, ok, err := st.FindByIdempotencyKey(ctx, "K1")
	if err != nil || !ok {
		t.Fatalf("no origin row: ok=%v err=%v", ok, err)
	}
	var won payload
	if err := json.Unmarshal(row.Payload, &won); err != nil {
		t.Fatal(err)
	}
	firsts := 0
	for i, r := range replies {
		if r != won.Reply {
			if !errors.Is(errs[i], ErrIdempotencyConflict) || ids[i] != "" {
				t.Fatalf("caller %d (%s, lost) = (%q, %v), want ErrIdempotencyConflict", i, r, ids[i], errs[i])
			}
			continue
		}
		if errs[i] != nil || ids[i] != row.CorrelationID {
			t.Fatalf("caller %d (%s, won) = (%q, %v), want the winner's id %s", i, r, ids[i], errs[i], row.CorrelationID)
		}
		if !replays[i] {
			firsts++
		}
	}
	if firsts != 1 || reached.Load() != 1 {
		t.Fatalf("%d non-replayed calls and %d provider replies, want exactly 1 of each", firsts, reached.Load())
	}
}

// --- idempotency guards (p1-idempotency, batch A2b) --------------------------

// A replay and a refused request write nothing: the whole log (head and row count) and the Changed
// channel are the same afterwards, and the provider hears nothing more.
func TestReplayWritesNothing(t *testing.T) {
	for name, c := range map[string]struct {
		key, pid string
		r        provider.Reply
		want     error // nil = a replay
	}{
		"replay":                 {"K1", "p1", provider.Once, nil},
		"conflicting reply":      {"K1", "p1", provider.Reject, ErrIdempotencyConflict},
		"conflicting permission": {"K1", "p2", provider.Once, ErrIdempotencyConflict},
		"conflicting kind":       {"K9", "p1", provider.Once, ErrIdempotencyConflict}, // K9 belongs to a node.prompt row
		"unknown permission":     {"K2", "p-unknown", provider.Once, ErrUnknownPermission},
	} {
		t.Run(name, func(t *testing.T) {
			var reached atomic.Int32 // counts attempts, which the fake's own call log hides for a resolved permission
			svc, st := newService(t, probe{Fake: quiet(), onReply: func() { reached.Add(1) }})
			ask(t, svc, "s1", "p1")
			ask(t, svc, "s1", "p2")
			approveKeyed(t, svc, "K1", "p1", provider.Once)
			b := `{"session_id":"s1","permission_id":"p1","reply":"once","idempotency_key":"K9"}`
			if _, err := st.Append(ctx, nil, events.Event{TS: "t", Type: "node.prompt", SessionID: "s1", CorrelationID: "op-0123456789abcdef", Payload: []byte(b)}); err != nil {
				t.Fatal(err)
			}
			check := noWrite(t, st)
			_, replayed, err := svc.ApproveKeyed(ctx, c.key, c.pid, c.r)
			check()
			if !errors.Is(err, c.want) || replayed != (c.want == nil) {
				t.Fatalf("ApproveKeyed = (replayed %v, %v), want error %v", replayed, err, c.want)
			}
			if reached.Load() != 1 {
				t.Fatalf("%d provider reply attempts, want only the first call's", reached.Load())
			}
		})
	}
}

// Rule (S1): a Service method never reads the store while its transaction is open. The store holds
// one connection, so a read inside a transaction deadlocks; every read happens before Begin.
//
// scanTxReads checks it on the AST of internal/commands/service.go under root. A transaction region
// is the statement of a block that calls store.Begin (or BeginTx) through the receiver, up to the
// next statement of that block that calls store.Commit. Inside it, and in the whole body of the
// tx-taking helpers append, step and advance, only a short list of calls rooted at the receiver is
// allowed; calls not rooted at it (slices.Contains, fail, newID, fmt.*, tx.Rollback) are ordinary
// and pass. It also reports a Begin without a Commit in the same block, and any non-test file
// outside service.go and store.go that calls .Begin( / .BeginTx(.
//
// It is a guard against drift, not a proof. Known false negatives: an alias made before Begin
// (st := s.store), a function value captured earlier and called inside, a package-level function
// handed s or s.store as an argument, a goroutine, and a read two calls deep below append, step or
// advance. A new legitimate s.* call inside a region fails until it is added below (intended friction).
var (
	txCalls     = []string{"store.Begin", "store.BeginTx", "store.Commit", "append", "step", "advance", "injectFault"}
	helperCalls = []string{"append", "step", "injectFault", "clock", "store.Append"}
	txHelpers   = []string{"append", "step", "advance"}
	// credentials.go and pushtokens.go open their own short, self-contained transactions on the
	// credential tables (revoke + token delete, token upsert); neither touches the event log.
	beginFiles = []string{"internal/commands/service.go", "internal/events/store.go",
		"internal/events/credentials.go", "internal/events/pushtokens.go"}
)

// rootedPath is the dotted selector path of e when it starts at the identifier recv ("store.Commit"
// for s.store.Commit, "step" for s.step), and false for anything else.
func rootedPath(e ast.Expr, recv string) (string, bool) {
	switch x := e.(type) {
	case *ast.Ident:
		return "", x.Name == recv
	case *ast.SelectorExpr:
		p, ok := rootedPath(x.X, recv)
		if !ok {
			return "", false
		}
		if p == "" {
			return x.Sel.Name, true
		}
		return p + "." + x.Sel.Name, true
	}
	return "", false
}

// callsIn reports every call rooted at recv inside n. With direct set it does not descend into
// nested blocks or function literals, so it answers "does this statement itself call it".
func callsIn(n ast.Node, recv string, direct bool, f func(path string, pos token.Pos)) {
	ast.Inspect(n, func(x ast.Node) bool {
		switch x := x.(type) {
		case *ast.BlockStmt, *ast.FuncLit:
			return !direct
		case *ast.CallExpr:
			if sel, ok := x.Fun.(*ast.SelectorExpr); ok {
				if p, ok := rootedPath(sel, recv); ok {
					f(p, x.Pos())
				}
			}
		}
		return true
	})
}

func directlyCalls(n ast.Node, recv string, paths ...string) (hit bool) {
	callsIn(n, recv, true, func(p string, _ token.Pos) { hit = hit || slices.Contains(paths, p) })
	return hit
}

func stmtList(n ast.Node) []ast.Stmt {
	switch x := n.(type) {
	case *ast.BlockStmt:
		return x.List
	case *ast.CaseClause:
		return x.Body
	case *ast.CommClause:
		return x.Body
	}
	return nil
}

// scanTxReads returns the violations found under root and the number of transaction regions it
// checked (the caller decides how many it expects, so a scan that matches nothing cannot pass).
func scanTxReads(root string) (found []string, regions int) {
	svc := filepath.Join(root, "internal", "commands", "service.go")
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, svc, nil, 0)
	if err != nil {
		return []string{"cannot parse service.go: " + err.Error()}, 0
	}
	for _, d := range file.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok || fd.Recv == nil || len(fd.Recv.List) == 0 || len(fd.Recv.List[0].Names) == 0 || fd.Body == nil {
			continue
		}
		recv, name := fd.Recv.List[0].Names[0].Name, fd.Name.Name
		bad := func(pos token.Pos, what string) {
			found = append(found, fmt.Sprintf("%s (line %d): %s", name, fset.Position(pos).Line, what))
		}
		if slices.Contains(txHelpers, name) {
			callsIn(fd.Body, recv, false, func(p string, pos token.Pos) {
				if !slices.Contains(helperCalls, p) {
					bad(pos, "s."+p+" inside a tx-taking helper")
				}
			})
		}
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			list := stmtList(n)
			for i := 0; i < len(list); i++ {
				if !directlyCalls(list[i], recv, "store.Begin", "store.BeginTx") {
					continue
				}
				j := slices.IndexFunc(list[i+1:], func(s ast.Stmt) bool { return directlyCalls(s, recv, "store.Commit") })
				if j < 0 {
					bad(list[i].Pos(), "Begin without a Commit in the same block")
					continue
				}
				regions++
				j += i + 1
				for _, s := range list[i : j+1] {
					callsIn(s, recv, false, func(p string, pos token.Pos) {
						if !slices.Contains(txCalls, p) {
							bad(pos, "s."+p+" inside a transaction")
						}
					})
				}
				i = j
			}
			return true
		})
	}
	begins := []string{".Be" + "gin(", ".Be" + "ginTx("}
	werr := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(d.Name(), ".go") || strings.HasSuffix(d.Name(), "_test.go") {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if slices.ContainsFunc(begins, func(s string) bool { return strings.Contains(string(b), s) }) && !slices.Contains(beginFiles, rel) {
			found = append(found, rel+": opens a transaction; only the files in beginFiles may")
		}
		return nil
	})
	if werr != nil {
		found = append(found, "walk: "+werr.Error())
	}
	return found, regions
}

func TestNoStoreReadInsideTx(t *testing.T) {
	// txBody is a service.go whose one method holds a transaction and runs inside in it.
	txBody := func(inside string) string {
		return "package commands\n\nfunc (s *Service) Run(ctx context.Context) error {\n\ttx, err := s.store.Begin(ctx)\n" +
			"\tif err != nil {\n\t\treturn err\n\t}\n\tdefer tx.Rollback()\n\t" + inside + "\n\treturn s.store.Commit(tx)\n}\n"
	}
	plant := func(t *testing.T, files map[string]string) string {
		t.Helper()
		root := t.TempDir()
		for rel, src := range files {
			p := filepath.Join(root, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return root
	}
	svcFile := "internal/commands/service.go"

	t.Run("real service.go is clean", func(t *testing.T) {
		found, regions := scanTxReads(filepath.Join("..", ".."))
		// Ingest, recover, Abort and Approve: fewer means the scan stopped seeing them.
		if regions < 4 {
			t.Fatalf("found %d transaction regions, want at least 4: the scan proves nothing", regions)
		}
		if len(found) != 0 {
			t.Fatalf("store reads inside a transaction (read before Begin: the store holds one connection):\n  %s", strings.Join(found, "\n  "))
		}
	})
	t.Run("ordinary calls pass", func(t *testing.T) {
		inside := `_ = slices.Contains(xs, "a"); _ = fail("c", "m"); _ = []byte("x"); _ = newID("c-"); _ = fmt.Sprint(1)
	if err := s.step(ctx, tx, c, Requested, 0, nil); err != nil {
		return err
	}`
		root := plant(t, map[string]string{
			svcFile:                      txBody(inside),
			"internal/events/store.go":   "package events\nfunc f() { _, _ = s.db.Begin() }\n",
			"internal/api/other_test.go": "package api\nfunc f() { st.Begin(ctx) }\n",
			"internal/api/handlers.go":   "package api\nfunc f() { st.Commit(tx) }\n",
		})
		if found, regions := scanTxReads(root); len(found) != 0 || regions != 1 {
			t.Fatalf("found %q in %d regions, want nothing in 1", found, regions)
		}
	})
	t.Run("planted violation fails", func(t *testing.T) {
		for name, c := range map[string]struct{ src, want string }{
			"store read":        {txBody(`s.store.FindByIdempotencyKey(ctx, "k")`), "s.store.FindByIdempotencyKey inside a transaction"},
			"replay":            {txBody(`s.replay(ctx, "k", "t", nil)`), "s.replay inside a transaction"},
			"resolved":          {txBody(`s.resolved(ctx, "p")`), "s.resolved inside a transaction"},
			"session project":   {txBody(`s.store.SessionProject(ctx, "s")`), "s.store.SessionProject inside a transaction"},
			"in a func literal": {txBody(`func() { s.openCmds(ctx, "s") }()`), "s.openCmds inside a transaction"},
			"in a helper body":  {"package commands\nfunc (s *Service) step() { s.store.Latest(ctx) }\n", "step (line 2): s.store.Latest inside a tx-taking helper"},
			"begin, no commit":  {"package commands\nfunc (s *Service) Run() { tx, _ := s.store.Begin(ctx); _ = tx }\n", "Begin without a Commit"},
		} {
			t.Run(name, func(t *testing.T) {
				found, _ := scanTxReads(plant(t, map[string]string{svcFile: c.src}))
				if len(found) != 1 || !strings.Contains(found[0], c.want) {
					t.Fatalf("found %q, want exactly one containing %q", found, c.want)
				}
			})
		}
	})
	t.Run("planted Begin in another file fails", func(t *testing.T) {
		root := plant(t, map[string]string{svcFile: txBody(""), "internal/api/handlers.go": "package api\nfunc f() { st.Begin(ctx) }\n"})
		found, _ := scanTxReads(root)
		if len(found) != 1 || !strings.HasPrefix(found[0], "internal/api/handlers.go: opens a transaction") {
			t.Fatalf("found %q, want the handlers.go Begin", found)
		}
	})
}

// --- idempotency keys on prompt and abort (p1-idempotency, batch B1a) --------

// callsTo counts the provider calls of one method the fake recorded.
func callsTo(f *fake.Fake, method string) (n int) {
	for _, c := range f.Calls {
		if c.Method == method {
			n++
		}
	}
	return n
}

func promptKeyed(t *testing.T, svc *Service, key, sid, text string) (op string, replayed bool) {
	t.Helper()
	op, replayed, err := svc.PromptKeyed(ctx, key, sid, text)
	if err != nil {
		t.Fatalf("PromptKeyed(%q, %q): %v", key, sid, err)
	}
	return op, replayed
}

func abortKeyed(t *testing.T, svc *Service, key, sid string) (op string, replayed bool) {
	t.Helper()
	op, replayed, err := svc.AbortKeyed(ctx, key, sid)
	if err != nil {
		t.Fatalf("AbortKeyed(%q, %q): %v", key, sid, err)
	}
	return op, replayed
}

// A prompt replayed under its key writes nothing, does not reach the provider again and hands back
// the first call's operation id.
func TestPromptReplay(t *testing.T) {
	f := fake.New()
	svc, st := newService(t, f)
	op, replayed := promptKeyed(t, svc, "K1", "s1", "hi")
	if replayed || !opIDRe.MatchString(op) {
		t.Fatalf("first call = (%q, %v), want a new op- id and no replay", op, replayed)
	}
	wantKeyHolders(t, st, "node.prompt=K1")
	check := noWrite(t, st)
	op2, replayed := promptKeyed(t, svc, "K1", "s1", "hi")
	check()
	if op2 != op || !replayed {
		t.Fatalf("replay = (%q, %v), want (%q, true)", op2, replayed, op)
	}
	if n := callsTo(f, "SendPrompt"); n != 1 {
		t.Fatalf("%d SendPrompt calls, want the first call's only", n)
	}
}

// The key is one more field of the node.prompt / node.abort payload, present only when given.
func TestPromptKeyPayload(t *testing.T) {
	svc, st := newService(t, fake.New())
	promptKeyed(t, svc, "K1", "s1", "hi")
	promptKeyed(t, svc, "", "s1", "hi")
	abortKeyed(t, svc, "K2", "s1")
	abortKeyed(t, svc, "", "s1")
	var got []string
	for _, typ := range []string{"node.prompt", "node.abort"} {
		got = append(got, payloads(t, st, typ)...)
	}
	want := []string{
		`{"idempotency_key":"K1","session_id":"s1","text":"hi"}`, `{"session_id":"s1","text":"hi"}`,
		`{"idempotency_key":"K2","session_id":"s1"}`, `{"session_id":"s1"}`,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("payloads\n got %v\nwant %v", got, want)
	}
}

// A replay of a prompt the provider refused reports that failure again: the node.error is found
// under the operation id, nothing is written and the provider is not called a second time.
func TestPromptReplayProviderFailure(t *testing.T) {
	f := fake.New()
	boom := errors.New("boom")
	f.OnPrompt = func(fake.Call) ([]provider.Event, error) { return nil, boom }
	svc, st := newService(t, f)
	op, replayed, err := svc.PromptKeyed(ctx, "K1", "s1", "hi")
	if !errors.Is(err, ErrProvider) || replayed || !opIDRe.MatchString(op) {
		t.Fatalf("first call = (%q, %v, %v), want an op- id and ErrProvider", op, replayed, err)
	}
	check := noWrite(t, st)
	op2, replayed, err := svc.PromptKeyed(ctx, "K1", "s1", "hi")
	check()
	if op2 != op || !replayed || !errors.Is(err, ErrProvider) || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("replay = (%q, %v, %v), want (%q, true, ErrProvider boom)", op2, replayed, err, op)
	}
	if n := callsTo(f, "SendPrompt"); n != 1 {
		t.Fatalf("%d SendPrompt calls, want 1", n)
	}
	prompts, errs := rowsOf(t, st, "node.prompt"), rowsOf(t, st, "node.error")
	if len(errs) != 1 || errs[0].CausationID != prompts[0].Seq {
		t.Fatalf("node.error rows %+v, want one citing node.prompt seq %d", errs, prompts[0].Seq)
	}
	wantKeyHolders(t, st, "node.prompt=K1") // never on the node.error
}

// The same key with another text or another session is a different request: refused, nothing
// written, nothing sent, and the error names neither the key nor the text.
func TestPromptReplayConflict(t *testing.T) {
	const key, text = "secret-key-77", "secret prompt text"
	for name, c := range map[string]struct{ sid, text string }{
		"other text": {"s1", "bye"}, "other session": {"s2", text},
	} {
		t.Run(name, func(t *testing.T) {
			f := fake.New()
			svc, st := newService(t, f)
			promptKeyed(t, svc, key, "s1", text)
			check := noWrite(t, st)
			op, replayed, err := svc.PromptKeyed(ctx, key, c.sid, c.text)
			check()
			if !errors.Is(err, ErrIdempotencyConflict) || op != "" || replayed {
				t.Fatalf("PromptKeyed = (%q, %v, %v), want ErrIdempotencyConflict and nothing else", op, replayed, err)
			}
			if strings.Contains(err.Error(), key) || strings.Contains(err.Error(), text) {
				t.Fatalf("the error names the key or the text: %v", err)
			}
			if n := callsTo(f, "SendPrompt"); n != 1 {
				t.Fatalf("%d SendPrompt calls, want the first call's only", n)
			}
		})
	}
}

// A replayed abort is inert: it cancels nothing, even a command opened after the first call, and
// the provider hears the abort once.
func TestAbortReplayCancelsNothing(t *testing.T) {
	f := quiet()
	svc, st := newService(t, f)
	ask(t, svc, "s1", "p1")
	ask(t, svc, "s1", "p2")
	first, _ := approveKeyed(t, svc, "", "p1", provider.Once)
	op, replayed := abortKeyed(t, svc, "K1", "s1")
	if replayed || !opIDRe.MatchString(op) {
		t.Fatalf("first abort = (%q, %v), want a new op- id and no replay", op, replayed)
	}
	wantState(t, st, first, Cancelled)
	second, _ := approveKeyed(t, svc, "", "p2", provider.Once) // opened after the abort
	wantState(t, st, second, Acknowledged)
	check := noWrite(t, st)
	op2, replayed := abortKeyed(t, svc, "K1", "s1")
	check()
	if op2 != op || !replayed {
		t.Fatalf("replay = (%q, %v), want (%q, true)", op2, replayed, op)
	}
	wantState(t, st, second, Acknowledged)
	if n := callsTo(f, "Abort"); n != 1 {
		t.Fatalf("%d provider Abort calls, want 1", n)
	}
}

// A replay of an abort the provider refused reports that failure again, with no row and no call.
func TestAbortReplayProviderFailure(t *testing.T) {
	var attempts int
	boom := errors.New("boom")
	svc, st := newService(t, abortProbe{Fake: fake.New(), onAbort: func() { attempts++ }, err: boom})
	op, replayed, err := svc.AbortKeyed(ctx, "K1", "s1")
	if !errors.Is(err, ErrProvider) || replayed || !opIDRe.MatchString(op) {
		t.Fatalf("first call = (%q, %v, %v), want an op- id and ErrProvider", op, replayed, err)
	}
	check := noWrite(t, st)
	op2, replayed, err := svc.AbortKeyed(ctx, "K1", "s1")
	check()
	if op2 != op || !replayed || !errors.Is(err, ErrProvider) || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("replay = (%q, %v, %v), want (%q, true, ErrProvider boom)", op2, replayed, err, op)
	}
	if attempts != 1 {
		t.Fatalf("%d provider Abort attempts, want 1", attempts)
	}
	wantKeyHolders(t, st, "node.abort=K1")
}

// The same key aborting another session is refused: that session's open command stays open and the
// provider is not asked again.
func TestAbortReplayConflictOtherSession(t *testing.T) {
	const key = "secret-key-77"
	f := quiet()
	svc, st := newService(t, f)
	ask(t, svc, "s2", "p2")
	other, _ := approveKeyed(t, svc, "", "p2", provider.Once)
	abortKeyed(t, svc, key, "s1")
	check := noWrite(t, st)
	op, replayed, err := svc.AbortKeyed(ctx, key, "s2")
	check()
	if !errors.Is(err, ErrIdempotencyConflict) || op != "" || replayed {
		t.Fatalf("AbortKeyed = (%q, %v, %v), want ErrIdempotencyConflict and nothing else", op, replayed, err)
	}
	if strings.Contains(err.Error(), key) {
		t.Fatalf("the error names the key: %v", err)
	}
	wantState(t, st, other, Acknowledged)
	if n := callsTo(f, "Abort"); n != 1 {
		t.Fatalf("%d provider Abort calls, want the first call's only", n)
	}
}

// One key never serves two kinds of operation: each ordered pair of reply, prompt and abort is
// refused with no row, no provider call and an error that names neither the key nor the text.
func TestIdempotencyCrossEndpointConflict(t *testing.T) {
	const key, text = "secret-key-77", "secret prompt text"
	ops := map[string]func(svc *Service) error{
		"reply":  func(svc *Service) error { _, _, err := svc.ApproveKeyed(ctx, key, "p1", provider.Once); return err },
		"prompt": func(svc *Service) error { _, _, err := svc.PromptKeyed(ctx, key, "s1", text); return err },
		"abort":  func(svc *Service) error { _, _, err := svc.AbortKeyed(ctx, key, "s1"); return err },
	}
	for first, a := range ops {
		for second, b := range ops {
			if first == second {
				continue
			}
			t.Run(first+" then "+second, func(t *testing.T) {
				f := quiet()
				svc, st := newService(t, f)
				ask(t, svc, "s1", "p1")
				if err := a(svc); err != nil {
					t.Fatal(err)
				}
				calls := len(f.Calls)
				check := noWrite(t, st)
				err := b(svc)
				check()
				if !errors.Is(err, ErrIdempotencyConflict) {
					t.Fatalf("second operation = %v, want ErrIdempotencyConflict", err)
				}
				if strings.Contains(err.Error(), key) || strings.Contains(err.Error(), text) {
					t.Fatalf("the error names the key or the text: %v", err)
				}
				if len(f.Calls) != calls {
					t.Fatalf("provider calls %+v, want none after the first", f.Calls)
				}
			})
		}
	}
}

// Without a key nothing is deduplicated: "" is not a key, so identical keyless calls each make their
// own operation and none of them carries a key field.
func TestKeylessCallsNeverCollide(t *testing.T) {
	f := fake.New()
	svc, st := newService(t, f)
	seen := map[string]bool{}
	for range 2 {
		for _, op := range []func() (string, bool){
			func() (string, bool) { return promptKeyed(t, svc, "", "s1", "hi") },
			func() (string, bool) { return abortKeyed(t, svc, "", "s1") },
		} {
			id, replayed := op()
			if replayed || seen[id] {
				t.Fatalf("keyless call = (%q, %v), want a fresh operation", id, replayed)
			}
			seen[id] = true
		}
	}
	if err := svc.Prompt(ctx, "s1", "hi"); err != nil {
		t.Fatal(err)
	}
	if err := svc.Abort(ctx, "s1"); err != nil {
		t.Fatal(err)
	}
	if got := types(t, st); len(got) != 6 || callsTo(f, "SendPrompt") != 3 || callsTo(f, "Abort") != 3 {
		t.Fatalf("rows %v and calls %+v, want 6 rows and 3 prompts and 3 aborts sent", got, f.Calls)
	}
	wantKeyHolders(t, st) // no key anywhere, not even an empty one
}

// Eight prompts and eight aborts released together, one key per group: one origin row each, one
// provider call each, the same op id everywhere, and exactly one caller per group that is not a replay.
func TestConcurrentPromptsAndAborts(t *testing.T) {
	f := fake.New()
	svc, st := newService(t, f)
	const n = 8
	ops, replays, errs := make([]string, 2*n), make([]bool, 2*n), make([]error, 2*n)
	together(2*n, func(i int) {
		if i < n {
			ops[i], replays[i], errs[i] = svc.PromptKeyed(ctx, "KP", "s1", "hi")
		} else {
			ops[i], replays[i], errs[i] = svc.AbortKeyed(ctx, "KA", "s1")
		}
	})
	for _, g := range [][2]int{{0, n}, {n, 2 * n}} {
		firsts := 0
		for i := g[0]; i < g[1]; i++ {
			if errs[i] != nil || ops[i] != ops[g[0]] {
				t.Fatalf("caller %d = (%q, %v), want the op %q and no error", i, ops[i], errs[i], ops[g[0]])
			}
			if !replays[i] {
				firsts++
			}
		}
		if firsts != 1 {
			t.Fatalf("group %v: %d non-replayed calls, want exactly 1", g, firsts)
		}
	}
	if got := keyHolders(t, st); len(got) != 2 || !slices.Contains(got, "node.prompt=KP") || !slices.Contains(got, "node.abort=KA") { // the groups interleave
		t.Fatalf("rows carrying idempotency_key %v, want one node.prompt and one node.abort", got)
	}
	if len(rowsOf(t, st, "node.prompt")) != 1 || len(rowsOf(t, st, "node.abort")) != 1 {
		t.Fatalf("rows %v, want one node.prompt and one node.abort", types(t, st))
	}
	if callsTo(f, "SendPrompt") != 1 || callsTo(f, "Abort") != 1 {
		t.Fatalf("provider calls %+v, want one prompt and one abort", f.Calls)
	}
}

// A replay and a refused request of a prompt or abort write nothing: the whole log and the Changed
// channel are the same afterwards, and the provider hears nothing more.
func TestReplayWritesNothingPromptAbort(t *testing.T) {
	for name, c := range map[string]struct {
		do   func(svc *Service) (replayed bool, err error)
		want error // nil = a replay
	}{
		"prompt replay": {func(svc *Service) (bool, error) { _, r, err := svc.PromptKeyed(ctx, "KP", "s1", "hi"); return r, err }, nil},
		"prompt other text": {func(svc *Service) (bool, error) { _, r, err := svc.PromptKeyed(ctx, "KP", "s1", "bye"); return r, err },
			ErrIdempotencyConflict},
		"prompt other session": {func(svc *Service) (bool, error) { _, r, err := svc.PromptKeyed(ctx, "KP", "s2", "hi"); return r, err },
			ErrIdempotencyConflict},
		"abort replay": {func(svc *Service) (bool, error) { _, r, err := svc.AbortKeyed(ctx, "KA", "s1"); return r, err }, nil},
		"abort other session": {func(svc *Service) (bool, error) { _, r, err := svc.AbortKeyed(ctx, "KA", "s2"); return r, err },
			ErrIdempotencyConflict},
		"prompt key on abort": {func(svc *Service) (bool, error) { _, r, err := svc.AbortKeyed(ctx, "KP", "s1"); return r, err },
			ErrIdempotencyConflict},
		"abort key on prompt": {func(svc *Service) (bool, error) { _, r, err := svc.PromptKeyed(ctx, "KA", "s1", "hi"); return r, err },
			ErrIdempotencyConflict},
		"reply key on prompt": {func(svc *Service) (bool, error) { _, r, err := svc.PromptKeyed(ctx, "KR", "s1", "hi"); return r, err },
			ErrIdempotencyConflict},
	} {
		t.Run(name, func(t *testing.T) {
			f := quiet()
			svc, st := newService(t, f)
			ask(t, svc, "s1", "p1")
			approveKeyed(t, svc, "KR", "p1", provider.Once)
			promptKeyed(t, svc, "KP", "s1", "hi")
			abortKeyed(t, svc, "KA", "s1")
			calls := len(f.Calls)
			check := noWrite(t, st)
			replayed, err := c.do(svc)
			check()
			if !errors.Is(err, c.want) || replayed != (c.want == nil) {
				t.Fatalf("call = (replayed %v, %v), want error %v", replayed, err, c.want)
			}
			if len(f.Calls) != calls {
				t.Fatalf("provider calls %+v, want none after the setup's", f.Calls)
			}
		})
	}
}

// --- project attribution (p1-projects, B2) ---------------------------------

func askIn(t *testing.T, svc *Service, sid, pid, project string) {
	t.Helper()
	if err := svc.Ingest(ctx, provider.Event{Type: provider.PermissionAsked, SessionID: sid, PermissionID: pid, ProjectID: project}); err != nil {
		t.Fatal(err)
	}
}

// projectsOf is the project_id of every row of corr, in order, "" for NULL.
func projectsOf(t *testing.T, st *events.Store, corr string) (out []string) {
	t.Helper()
	for _, e := range byCorr(t, st, corr) {
		out = append(out, e.ProjectID)
	}
	return out
}

func wantAll(t *testing.T, got []string, n int, project string) {
	t.Helper()
	if !reflect.DeepEqual(got, repeat(n, project)) {
		t.Fatalf("project_id of the command rows = %q, want %d x %q", got, n, project)
	}
}

func TestProviderRowsStamped(t *testing.T) {
	svc, st := newService(t, fake.New())
	askIn(t, svc, "s1", "p1", "A")
	askIn(t, svc, "s1", "p2", "")
	if err := svc.Ingest(ctx, provider.Event{Type: provider.SessionStatus, SessionID: "s1", ProjectID: "B", Raw: []byte(`{"status":{"type":"busy"}}`)}); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range rowsOf(t, st, "provider.permission.asked") {
		got = append(got, e.ProjectID)
	}
	for _, e := range rowsOf(t, st, "provider.session.status") {
		got = append(got, e.ProjectID)
	}
	if want := []string{"A", "", "B"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("provider row projects = %q, want %q", got, want)
	}
}

// A command keeps the project of its own asked row: a later event stamped otherwise (or a
// NULL asked row met by a stamped one) never changes it.
func TestCommandChainInheritsProject(t *testing.T) {
	svc, st := newService(t, quiet())
	askIn(t, svc, "s1", "p1", "A")
	id, _ := approveKeyed(t, svc, "", "p1", provider.Once)
	for _, typ := range []string{"busy", "idle"} {
		ev := statusEvent("s1", typ)
		ev.ProjectID = "B"
		if err := svc.Ingest(ctx, ev); err != nil {
			t.Fatal(err)
		}
	}
	wantState(t, st, id, Succeeded)
	wantAll(t, projectsOf(t, st, id), 6, "A") // REQUESTED ACCEPTED DISPATCHED ACKNOWLEDGED EXECUTING SUCCEEDED
}

func TestUnstampedAskedAllNull(t *testing.T) {
	svc, st := newService(t, quiet())
	askIn(t, svc, "s1", "p1", "")
	id, _ := approveKeyed(t, svc, "", "p1", provider.Once)
	ev := statusEvent("s1", "busy")
	ev.ProjectID = "B"
	if err := svc.Ingest(ctx, ev); err != nil {
		t.Fatal(err)
	}
	wantAll(t, projectsOf(t, st, id), 5, "")
}

func TestRecoveryAndAbortProject(t *testing.T) {
	f := fake.New()
	svc, st := newService(t, f)
	f.Ask("s1", "p1")
	askIn(t, svc, "s1", "p1", "A")
	askIn(t, svc, "s2", "p2", "B")
	stepAll(t, svc, &cmd{payload: payload{CommandID: "cmd-p1", Kind: kind, PermissionID: "p1", Reply: provider.Once}, session: "s1", project: "A"}, toAck[:3])
	stepAll(t, svc, &cmd{payload: payload{CommandID: "cmd-p2", Kind: kind, PermissionID: "p2", Reply: provider.Once}, session: "s2", project: "B"}, toAck)
	if err := svc.RunRecovery(ctx); err != nil {
		t.Fatal(err)
	}
	if err := svc.Abort(ctx, "s2"); err != nil {
		t.Fatal(err)
	}
	wantState(t, st, "cmd-p1", Failed)
	wantState(t, st, "cmd-p2", Cancelled)
	wantAll(t, projectsOf(t, st, "cmd-p1"), 4, "A") // REQUESTED ACCEPTED DISPATCHED FAILED
	wantAll(t, projectsOf(t, st, "cmd-p2"), 5, "B") // ... ACKNOWLEDGED CANCELLED
}

// --- node rows resolve their project from the log (p1-projects, B3) ---------

// firstProject is the project_id of the single row of typ.
func firstProject(t *testing.T, st *events.Store, typ string) string {
	t.Helper()
	rs := rowsOf(t, st, typ)
	if len(rs) != 1 {
		t.Fatalf("%d %s rows, want 1", len(rs), typ)
	}
	return rs[0].ProjectID
}

func TestPromptAfterProviderRowStamped(t *testing.T) {
	svc, st := newService(t, quiet())
	askIn(t, svc, "s1", "p1", "A")
	if err := svc.Prompt(ctx, "s1", "hi"); err != nil {
		t.Fatal(err)
	}
	if got := firstProject(t, st, "node.prompt"); got != "A" {
		t.Fatalf("node.prompt project = %q, want A", got)
	}
}

func TestSessionProjectNewestWins(t *testing.T) {
	svc, st := newService(t, quiet())
	askIn(t, svc, "s1", "p1", "A")
	askIn(t, svc, "s1", "p2", "B")
	askIn(t, svc, "s1", "p3", "")  // newer NULL row: skipped
	askIn(t, svc, "s2", "p4", "C") // another session: never read
	if err := svc.Abort(ctx, "s1"); err != nil {
		t.Fatal(err)
	}
	if got := firstProject(t, st, "node.abort"); got != "B" {
		t.Fatalf("node.abort project = %q, want B", got)
	}
}

func TestNodeErrorSameProject(t *testing.T) {
	f := fake.New()
	f.OnPrompt = func(fake.Call) ([]provider.Event, error) { return nil, errors.New("boom") }
	svc, st := newService(t, f)
	askIn(t, svc, "s1", "p1", "A")
	if err := svc.Prompt(ctx, "s1", "hi"); !errors.Is(err, ErrProvider) {
		t.Fatalf("got %v, want ErrProvider", err)
	}
	if p, e := firstProject(t, st, "node.prompt"), firstProject(t, st, "node.error"); p != "A" || e != "A" {
		t.Fatalf("node.prompt %q node.error %q, want both A", p, e)
	}
}

func TestPromptUnknownSessionNull(t *testing.T) {
	svc, st := newService(t, quiet())
	askIn(t, svc, "s1", "p1", "A") // another session has a project
	if err := svc.Prompt(ctx, "s_new", "hi"); err != nil {
		t.Fatal(err)
	}
	if got := firstProject(t, st, "node.prompt"); got != "" {
		t.Fatalf("node.prompt project = %q, want NULL", got)
	}
}

// Rows written before the first stamped event keep NULL (append-only); only later rows get a project.
func TestOldRowsUntouched(t *testing.T) {
	svc, st := newService(t, quiet())
	askIn(t, svc, "s1", "p1", "")
	before, _ := st.Read(ctx, 0)
	askIn(t, svc, "s1", "p2", "A")
	if err := svc.Prompt(ctx, "s1", "hi"); err != nil {
		t.Fatal(err)
	}
	after, _ := st.Read(ctx, 0)
	if !reflect.DeepEqual(after[:len(before)], before) {
		t.Fatalf("old rows changed: %+v -> %+v", before, after[:len(before)])
	}
	if got := firstProject(t, st, "node.prompt"); got != "A" {
		t.Fatalf("node.prompt project = %q, want A", got)
	}
}

func TestSessionProjectErrorReturned(t *testing.T) {
	svc, st := newService(t, quiet())
	st.Close()
	if err := svc.Prompt(ctx, "s1", "hi"); err == nil || errors.Is(err, ErrProvider) {
		t.Fatalf("got %v, want an infra error", err)
	}
}

// providerInTx lists lines of src that call the provider between s.store.Begin and
// s.store.Commit. The Node's lease heartbeat queues on the store's single connection
// behind an open transaction, with a 10s write timeout: a transaction held across a
// provider call (up to ProviderTimeout, 30s) would stall it and stop the Node.
func providerInTx(src string) (found []string) {
	in := false
	for i, line := range strings.Split(src, "\n") {
		switch {
		case strings.HasPrefix(line, "func "), strings.Contains(line, "s.store.Commit("):
			in = false
		case strings.Contains(line, "s.store.Begin("):
			in = true
		case in && (strings.Contains(line, "s.prov.") || strings.Contains(line, "callProvider(")):
			found = append(found, fmt.Sprintf("line %d: %s", i+1, strings.TrimSpace(line)))
		}
	}
	return found
}

func TestNoProviderCallInsideTx(t *testing.T) {
	b, err := os.ReadFile("service.go")
	if err != nil {
		t.Fatal(err)
	}
	if found := providerInTx(string(b)); len(found) != 0 {
		t.Fatalf("provider call while a store transaction is open:\n  %s", strings.Join(found, "\n  "))
	}
	planted := "func (s *Service) F() {\n\ttx, _ := s.store.Begin(ctx)\n\ts.callProvider(ctx, nil)\n\ts.store.Commit(tx)\n}\n"
	if len(providerInTx(planted)) != 1 {
		t.Fatal("the scan does not see a provider call inside a transaction")
	}
}
