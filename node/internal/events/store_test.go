package events

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

var ctx = context.Background()

func open(t *testing.T, path string) *Store {
	t.Helper()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func add(t *testing.T, s *Store, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		if _, err := s.Append(ctx, nil, Event{TS: "t", Type: "x", Payload: []byte(`{}`)}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestFreshOpenEmpty(t *testing.T) {
	evs, err := open(t, ":memory:").Read(ctx, 0)
	if err != nil || evs == nil || len(evs) != 0 {
		t.Fatalf("got %v %v", evs, err)
	}
}

func TestSequentialAppend(t *testing.T) {
	s := open(t, ":memory:")
	for want := int64(1); want <= 3; want++ {
		got, err := s.Append(ctx, nil, Event{TS: "t", Type: "x", Payload: []byte(`{}`)})
		if err != nil || got != want {
			t.Fatalf("got %d %v want %d", got, err, want)
		}
	}
}

func TestReopenResumeAndPastEnd(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.db")
	s, _ := Open(path)
	add(t, s, 5)
	before, _ := s.Read(ctx, 0)
	s.Close()

	s = open(t, path) // migration must be idempotent on reopen
	after, _ := s.Read(ctx, 0)
	if !reflect.DeepEqual(before, after) {
		t.Fatal("events changed across reopen")
	}
	if seq, _ := s.Append(ctx, nil, Event{TS: "t", Type: "x", Payload: []byte(`{}`)}); seq != 6 {
		t.Fatalf("seq %d want 6", seq)
	}
	got, _ := s.Read(ctx, 3)
	if len(got) != 3 || got[0].Seq != 4 || got[2].Seq != 6 {
		t.Fatalf("resume: %+v", got)
	}
	got, err := s.Read(ctx, 6)
	if err != nil || got == nil || len(got) != 0 {
		t.Fatalf("past end: %v %v", got, err)
	}
}

func TestAppendOnlyTriggers(t *testing.T) {
	s := open(t, ":memory:")
	add(t, s, 1)
	if _, err := s.db.Exec(`UPDATE events SET type='y'`); err == nil {
		t.Fatal("update allowed")
	}
	if _, err := s.db.Exec(`DELETE FROM events`); err == nil {
		t.Fatal("delete allowed")
	}
}

func TestStateQueries(t *testing.T) {
	s := open(t, ":memory:")
	put := func(state string) {
		p := `{"command_id":"c1","state":"` + state + `","permission_id":"p"}`
		if _, err := s.Append(ctx, nil, Event{TS: "t", Type: "command.transitioned", SessionID: "s1", CorrelationID: "c1", Payload: []byte(p)}); err != nil {
			t.Fatal(err)
		}
	}
	put("ACCEPTED")
	put("DISPATCHED")
	if st, _ := s.LatestState(ctx, "c1"); st != "DISPATCHED" {
		t.Fatalf("state %q", st)
	}
	if open, _ := s.OpenCommands(ctx, "s1"); len(open) != 1 || open[0].CorrelationID != "c1" {
		t.Fatalf("open %+v", open)
	}
	put("FAILED")
	if open, _ := s.OpenCommands(ctx, "s1"); len(open) != 0 {
		t.Fatalf("terminal command reported open: %+v", open)
	}
}

// TestSecondAcceptedSamePermissionAllowed is the store half of spec scenario
// "Existing database upgrades". Migration 002 dropped ux_perm_resolved, so a
// permission whose newest command ended FAILED or CANCELLED can reach ACCEPTED
// again. THE DATABASE NO LONGER ENFORCES "at most one approval per permission":
// two ACCEPTED rows for one permission id are legal, and the exclusivity is an
// application invariant only once Approve checks FindNonTerminalCommand. 003 constrains
// keyed rows only; two keyless ACCEPTED rows stay legal.
func TestSecondAcceptedSamePermissionAllowed(t *testing.T) {
	s := open(t, ":memory:")
	accept := func(cmd string) error {
		p := `{"command_id":"` + cmd + `","state":"ACCEPTED","permission_id":"p1"}`
		_, err := s.Append(ctx, nil, Event{TS: "t", Type: "command.transitioned", SessionID: "s1", CorrelationID: cmd, Payload: []byte(p)})
		return err
	}
	if err := accept("c1"); err != nil {
		t.Fatal(err)
	}
	if err := accept("c2"); err != nil {
		t.Fatalf("a permission retryable after a terminal command must reach ACCEPTED again: %v", err)
	}
	var n int
	if err := s.db.QueryRow(`SELECT count(*) FROM events WHERE json_extract(payload,'$.state')='ACCEPTED'`).Scan(&n); err != nil || n != 2 {
		t.Fatalf("%d ACCEPTED rows (%v), want 2", n, err)
	}
	// ErrUnique's only index is ux_idem_key, and its mapping must stay narrow: a
	// CHECK violation is not a unique violation.
	if _, err := s.Append(ctx, nil, Event{TS: "t", Type: "x", Payload: []byte(`not json`)}); err == nil || errors.Is(err, ErrUnique) {
		t.Fatalf("CHECK failure must not map to ErrUnique, got %v", err)
	}
}

func seqs(evs []Event) []int64 {
	out := []int64{}
	for _, e := range evs {
		out = append(out, e.Seq)
	}
	return out
}

func TestReadNLimit(t *testing.T) {
	s := open(t, ":memory:")
	add(t, s, 5)
	for _, c := range []struct {
		name  string
		from  int64
		limit int
		want  []int64
	}{
		{"first page", 0, 2, []int64{1, 2}},
		{"last partial page", 3, 2, []int64{4, 5}},
		{"past the end", 5, 2, []int64{}},
		{"zero is unbounded", 0, 0, []int64{1, 2, 3, 4, 5}},
		{"negative is unbounded", 2, -1, []int64{3, 4, 5}},
	} {
		got, err := s.ReadN(ctx, c.from, c.limit)
		if err != nil || got == nil || !reflect.DeepEqual(seqs(got), c.want) {
			t.Fatalf("%s: got %v %v, want %v", c.name, seqs(got), err, c.want)
		}
	}
}

// TestByCorrelation: rows of one correlation id, whatever their type, ascending, after
// afterSeq (exclusive), at most limit (<= 0 unbounded); an unknown id is empty, not nil.
func TestByCorrelation(t *testing.T) {
	s := open(t, ":memory:")
	put(t, s, "x", "", "", `{}`)                          // 1 NULL correlation
	put(t, s, "command.transitioned", "", "cmd-c", `{}`)  // 2
	put(t, s, "command.transitioned", "", "cmd-o", `{}`)  // 3 another command
	put(t, s, "node.prompt", "", "op-1", `{}`)            // 4 op id, shares it with 6
	put(t, s, "node.note", "", "cmd-c", `{}`)             // 5 any type counts
	put(t, s, "node.error", "", "op-1", `{}`)             // 6
	put(t, s, "command.transitioned", "", "cmd-c", `{}`)  // 7
	put(t, s, "command.transitioned", "", "cmd-cc", `{}`) // 8 prefix lookalike
	for _, c := range []struct {
		name  string
		corr  string
		after int64
		limit int
		want  []int64
	}{
		{"ascending, all types", "cmd-c", 0, 0, []int64{2, 5, 7}},
		{"after is exclusive and limit caps", "cmd-c", 2, 1, []int64{5}},
		{"after a middle row", "cmd-c", 5, 0, []int64{7}},
		{"limit caps from the start", "cmd-c", 0, 2, []int64{2, 5}},
		{"negative limit is unbounded", "cmd-c", 0, -1, []int64{2, 5, 7}},
		{"after the last row", "cmd-c", 7, 0, []int64{}},
		{"op id", "op-1", 0, 0, []int64{4, 6}},
		{"exact match, not a prefix", "cmd-cc", 0, 0, []int64{8}},
		{"unknown id", "cmd-zz", 0, 0, []int64{}},
		{"empty id never matches NULL", "", 0, 0, []int64{}},
	} {
		got, err := s.ByCorrelation(ctx, c.corr, c.after, c.limit)
		if err != nil || got == nil || !reflect.DeepEqual(seqs(got), c.want) {
			t.Fatalf("%s: got %v %v, want %v", c.name, seqs(got), err, c.want)
		}
		for _, e := range got {
			if e.CorrelationID != c.corr {
				t.Fatalf("%s: row %d has correlation %q", c.name, e.Seq, e.CorrelationID)
			}
		}
	}
}

// plan returns the detail column of EXPLAIN QUERY PLAN for q.
func plan(t *testing.T, s *Store, q string, args ...any) []string {
	t.Helper()
	rows, err := s.db.Query(`EXPLAIN QUERY PLAN `+q, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		out = append(out, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// TestByCorrelationPlan: the lookup walks ix_corr; no scan of any kind (an aliased scan
// reads "SCAN x") and the index order serves ORDER BY (no temp b-tree).
func TestByCorrelationPlan(t *testing.T) {
	got := plan(t, open(t, ":memory:"), qByCorr, "cmd-c", 0, -1)
	t.Logf("plan: %q", got)
	indexed := false
	for _, d := range got {
		indexed = indexed || strings.Contains(d, "USING INDEX ix_corr")
		if strings.HasPrefix(d, "SCAN") || strings.Contains(d, "TEMP B-TREE") {
			t.Errorf("unexpected plan step: %q", d)
		}
	}
	if !indexed {
		t.Fatalf("plan does not use ix_corr: %q", got)
	}
}

// putC appends one row citing cause (0 = NULL) and returns its seq.
func putC(t testing.TB, s *Store, typ, corr string, cause int64) int64 {
	t.Helper()
	seq, err := s.Append(ctx, nil, Event{TS: "t", Type: typ, CorrelationID: corr, CausationID: cause, Payload: []byte(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	return seq
}

// TestCommandTrace: a command's own transition rows plus the rows they cite that are not
// its own, both ascending and non-nil.
func TestCommandTrace(t *testing.T) {
	s := open(t, ":memory:")
	const tr = "command.transitioned"
	putC(t, s, "provider.permission.asked", "", 0) // 1
	putC(t, s, "x", "", 0)                         // 2
	putC(t, s, tr, "cmd-a", 1)                     // 3 REQUESTED cites the asked row
	putC(t, s, tr, "cmd-a", 3)                     // 4 own chain link
	putC(t, s, tr, "cmd-a", 4)                     // 5 stranded DISPATCHED, cited by recovery below
	putC(t, s, "provider.session.status", "", 0)   // 6 idle, cited twice
	putC(t, s, tr, "cmd-b", 1)                     // 7 another command citing the same asked row
	putC(t, s, tr, "cmd-a", 5)                     // 8 recovery cites its own DISPATCHED
	putC(t, s, tr, "cmd-a", 6)                     // 9
	putC(t, s, tr, "cmd-a", 6)                     // 10
	putC(t, s, tr, "cmd-c", 7)                     // 11 its cause is another command's transition
	putC(t, s, tr, "cmd-old", 0)                   // 12 pre-ledger
	putC(t, s, tr, "cmd-old", 0)                   // 13 pre-ledger
	putC(t, s, "node.prompt", "op-1", 0)           // 14
	putC(t, s, "node.note", "cmd-d", 0)            // 15 same correlation id, not a transition
	putC(t, s, tr, "cmd-d", 15)                    // 16
	for _, c := range []struct {
		name          string
		id            string
		rows, because []int64
	}{
		{"own rows ascending, shared cause once, own links excluded", "cmd-a", []int64{3, 4, 5, 8, 9, 10}, []int64{1, 6}},
		{"another command and its causes excluded", "cmd-b", []int64{7}, []int64{1}},
		{"a cause that is another command's transition", "cmd-c", []int64{11}, []int64{7}},
		{"pre-ledger rows have no causes", "cmd-old", []int64{12, 13}, []int64{}},
		{"a cause with this id that is not a transition", "cmd-d", []int64{16}, []int64{15}},
		{"an op id is never a command", "op-1", []int64{}, []int64{}},
		{"unknown id", "cmd-zz", []int64{}, []int64{}},
		{"empty id never matches NULL", "", []int64{}, []int64{}},
	} {
		rows, causes, err := s.CommandTrace(ctx, c.id)
		if err != nil || rows == nil || causes == nil {
			t.Fatalf("%s: rows=%v causes=%v err=%v", c.name, rows, causes, err)
		}
		if !reflect.DeepEqual(seqs(rows), c.rows) || !reflect.DeepEqual(seqs(causes), c.because) {
			t.Fatalf("%s: rows %v causes %v, want %v %v", c.name, seqs(rows), seqs(causes), c.rows, c.because)
		}
		for _, e := range rows {
			if e.Type != tr || e.CorrelationID != c.id {
				t.Fatalf("%s: row %d is %s/%s, not an own row", c.name, e.Seq, e.Type, e.CorrelationID)
			}
		}
	}
}

// TestCommandTracePlan: the statement finds the command's rows through ix_corr and the cited
// rows through the primary key; no scan at all (an aliased scan of the log reads "SCAN x";
// only a materialised CTE, "SCAN c", is tolerated, as is a temp b-tree for ORDER BY). Real plan:
// SEARCH events USING INTEGER PRIMARY KEY (rowid=?) / LIST SUBQUERY 3 / MERGE (UNION) /
// SEARCH events USING INDEX ix_corr (correlation_id=?) twice / USE TEMP B-TREE FOR ORDER BY.
func TestCommandTracePlan(t *testing.T) {
	got := plan(t, open(t, ":memory:"), qTrace, "cmd-a")
	t.Logf("plan: %q", got)
	var corr, pk bool
	for _, d := range got {
		corr = corr || strings.Contains(d, "USING INDEX ix_corr")
		pk = pk || strings.Contains(d, "SEARCH events USING INTEGER PRIMARY KEY")
		if strings.HasPrefix(d, "SCAN") && d != "SCAN c" {
			t.Errorf("scan of the log: %q", d)
		}
	}
	if !corr || !pk {
		t.Fatalf("plan lacks ix_corr (%v) or the primary key lookup (%v): %q", corr, pk, got)
	}
}

// TestCommandTraceSnapshot: rows and causes come from one statement, so they agree even
// while rows are appended. A writer appends an external row and then a command row citing it;
// every result must hold, for every own row, its non-own cause, and no cause nobody cites.
func TestCommandTraceSnapshot(t *testing.T) {
	s := open(t, ":memory:")
	check := func(rows, causes []Event) {
		t.Helper()
		in := map[int64]bool{}
		for _, c := range causes {
			in[c.Seq] = true
		}
		cited := map[int64]bool{}
		for _, r := range rows {
			if r.CausationID != 0 {
				cited[r.CausationID] = true
				own := false
				for _, o := range rows {
					own = own || o.Seq == r.CausationID
				}
				if !own && !in[r.CausationID] {
					t.Fatalf("row %d cites %d, missing from causes %v", r.Seq, r.CausationID, seqs(causes))
				}
			}
		}
		for _, c := range causes {
			if !cited[c.Seq] {
				t.Fatalf("cause %d is cited by no returned row %v", c.Seq, seqs(rows))
			}
		}
	}
	// Between two calls: each is consistent and the later one has grown.
	putC(t, s, "x", "", 0)
	putC(t, s, "command.transitioned", "cmd-s", 1)
	r1, c1, err := s.CommandTrace(ctx, "cmd-s")
	if err != nil {
		t.Fatal(err)
	}
	check(r1, c1)
	putC(t, s, "command.transitioned", "cmd-s", putC(t, s, "x", "", 0))
	r2, c2, err := s.CommandTrace(ctx, "cmd-s")
	if err != nil {
		t.Fatal(err)
	}
	check(r2, c2)
	if len(r2) != len(r1)+1 || len(c2) != len(c1)+1 {
		t.Fatalf("second call did not grow by one row and one cause: %d/%d -> %d/%d", len(r1), len(c1), len(r2), len(c2))
	}
	// Forced contention: the test holds the one connection while a reader and then a writer
	// queue for it, then lets go. The pool hands the connection to either waiter. When the
	// reader wins, the writer is the only waiter, so it commits an external row plus the command
	// row citing it before any SECOND statement of the reader could run, and such a read would
	// return a cause no returned row cites. One statement cannot; the pool's pick is random,
	// so 16 rounds make a miss of the two-statement read negligible.
	for round := 0; round < 16; round++ {
		conn, err := s.db.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		base := s.db.Stats().WaitCount
		queued := func(n int64) {
			t.Helper()
			for dl := time.Now().Add(5 * time.Second); s.db.Stats().WaitCount < base+n; time.Sleep(time.Millisecond) {
				if time.Now().After(dl) {
					t.Fatal("a goroutine never queued for the connection")
				}
			}
		}
		var wg sync.WaitGroup
		var rows, causes []Event
		wg.Add(2)
		go func() {
			defer wg.Done()
			var err error
			if rows, causes, err = s.CommandTrace(ctx, "cmd-s"); err != nil {
				t.Error(err)
			}
		}()
		queued(1)
		go func() {
			defer wg.Done()
			tx, err := s.Begin(ctx)
			if err != nil {
				t.Error(err)
				return
			}
			ext, _ := s.Append(ctx, tx, Event{TS: "t", Type: "x", Payload: []byte(`{}`)})
			s.Append(ctx, tx, Event{TS: "t", Type: "command.transitioned", CorrelationID: "cmd-s", CausationID: ext, Payload: []byte(`{}`)})
			if err := s.Commit(tx); err != nil {
				t.Error(err)
			}
		}()
		queued(2)
		conn.Close()
		wg.Wait()
		check(rows, causes)
	}
	// Racing: a writer appends while the reader loops.
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 100; i++ {
			putC(t, s, "command.transitioned", "cmd-s", putC(t, s, "x", "", 0))
		}
	}()
	for running := true; running; {
		select {
		case <-done:
			running = false
		default:
		}
		rows, causes, err := s.CommandTrace(ctx, "cmd-s")
		if err != nil {
			t.Fatal(err)
		}
		check(rows, causes)
	}
}

func TestHead(t *testing.T) {
	s := open(t, ":memory:")
	if h, err := s.Head(ctx); err != nil || h != 0 {
		t.Fatalf("empty head = %d %v", h, err)
	}
	add(t, s, 3)
	if h, err := s.Head(ctx); err != nil || h != 3 {
		t.Fatalf("head = %d %v, want 3", h, err)
	}
}

func fired(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

func TestChangedFiresAfterCommitOnly(t *testing.T) {
	s := open(t, ":memory:")
	ev := Event{TS: "t", Type: "x", Payload: []byte(`{}`)}

	ch := s.Changed()
	if fired(ch) {
		t.Fatal("fired before any write")
	}
	if _, err := s.Append(ctx, nil, ev); err != nil {
		t.Fatal(err)
	}
	if !fired(ch) {
		t.Fatal("Append(nil tx) did not fire")
	}
	ch = s.Changed()
	if fired(ch) {
		t.Fatal("replacement channel is already closed")
	}

	// an Append inside a tx and a Rollback must not fire
	tx, _ := s.Begin(ctx)
	if _, err := s.Append(ctx, tx, ev); err != nil {
		t.Fatal(err)
	}
	if fired(ch) {
		t.Fatal("fired on tx Append")
	}
	tx.Rollback()
	if fired(ch) {
		t.Fatal("fired on Rollback")
	}

	// the later Commit fires the same channel, and the row is readable after the wake
	tx, _ = s.Begin(ctx)
	if _, err := s.Append(ctx, tx, ev); err != nil {
		t.Fatal(err)
	}
	if fired(ch) {
		t.Fatal("fired before Commit")
	}
	if err := s.Commit(tx); err != nil {
		t.Fatal(err)
	}
	if !fired(ch) {
		t.Fatal("Commit did not fire")
	}
	if got, _ := s.Read(ctx, 0); len(got) != 2 {
		t.Fatalf("read after wake saw %d rows, want 2", len(got))
	}

	// a failed commit must not fire
	ch = s.Changed()
	tx, _ = s.Begin(ctx)
	tx.Rollback()
	if err := s.Commit(tx); err == nil {
		t.Fatal("commit of a finished tx succeeded")
	}
	if fired(ch) {
		t.Fatal("fired on failed Commit")
	}
}

// fixture appends raw events for the read-model queries.
func put(t *testing.T, s *Store, typ, sid, corr, payload string) {
	t.Helper()
	if _, err := s.Append(ctx, nil, Event{TS: "t", Type: typ, SessionID: sid, CorrelationID: corr, Payload: []byte(payload)}); err != nil {
		t.Fatal(err)
	}
}

func asked(t *testing.T, s *Store, pid, sid, raw string) {
	t.Helper()
	put(t, s, "provider.permission.asked", sid, "", `{"session_id":"`+sid+`","permission_id":"`+pid+`","raw":`+raw+`}`)
}

func transition(t *testing.T, s *Store, cmd, pid, sid, state string) {
	t.Helper()
	put(t, s, "command.transitioned", sid, cmd, `{"command_id":"`+cmd+`","kind":"reply_permission","state":"`+state+`","permission_id":"`+pid+`"}`)
}

func TestPending(t *testing.T) {
	s := open(t, ":memory:")
	asked(t, s, "p1", "s1", `{"v":1}`)
	asked(t, s, "p1", "s1", `{"v":2}`) // dedupe: newest asked wins
	asked(t, s, "p2", "s1", `{}`)
	put(t, s, "provider.permission.replied", "s1", "", `{"session_id":"s1","permission_id":"p2"}`) // replied: excluded
	for i, st := range []string{"SUCCEEDED", "REJECTED"} {
		pid := "t" + st
		asked(t, s, pid, "s2", `{}`)
		transition(t, s, "c"+strconv.Itoa(i), pid, "s2", "REQUESTED")
		transition(t, s, "c"+strconv.Itoa(i), pid, "s2", st) // settled command: excluded
	}
	asked(t, s, "p3", "s3", `{}`)
	transition(t, s, "open1", "p3", "s3", "REQUESTED")
	transition(t, s, "open1", "p3", "s3", "ACCEPTED")
	transition(t, s, "open1", "p3", "s3", "DISPATCHED") // open command: returned with its LATEST state
	// a null raw is still listed
	asked(t, s, "p4", "s4", `null`)
	head, _ := s.Head(ctx)

	asOf, got, err := s.Pending(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if asOf != head {
		t.Fatalf("asOf %d != head %d", asOf, head)
	}
	type row struct{ PID, SID, Cmd, State, Raw string }
	var rows []row
	for _, a := range got {
		rows = append(rows, row{a.PermissionID, a.SessionID, a.CommandID, a.CommandState, string(a.Raw)})
	}
	want := []row{
		{"p1", "s1", "", "", `{"v":2}`},
		{"p3", "s3", "open1", "DISPATCHED", `{}`},
		{"p4", "s4", "", "", ``},
	}
	if !reflect.DeepEqual(rows, want) {
		t.Fatalf("pending:\n got %+v\nwant %+v", rows, want)
	}
	if got[0].AskedSeq != 2 {
		t.Fatalf("p1 AskedSeq %d, want 2 (newest asked)", got[0].AskedSeq)
	}
}

// A FAILED or CANCELLED command settles nothing (Service.resolved), so its permission
// stays retryable and must stay listed, carrying the failed command's state.
func TestPendingRetryable(t *testing.T) {
	s := open(t, ":memory:")
	for i, st := range []string{"FAILED", "CANCELLED"} {
		pid := "r" + st
		asked(t, s, pid, "s1", `{}`)
		transition(t, s, "c"+strconv.Itoa(i), pid, "s1", "REQUESTED")
		transition(t, s, "c"+strconv.Itoa(i), pid, "s1", st)
	}
	// failed, retried, then succeeded: settled again, so gone
	asked(t, s, "rs", "s1", `{}`)
	transition(t, s, "x1", "rs", "s1", "FAILED")
	transition(t, s, "x2", "rs", "s1", "SUCCEEDED")
	// failed, then replied (the provider did get the answer): not retryable
	asked(t, s, "rr", "s1", `{}`)
	transition(t, s, "y1", "rr", "s1", "FAILED")
	put(t, s, "provider.permission.replied", "s1", "", `{"session_id":"s1","permission_id":"rr"}`)
	_, got, err := s.Pending(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var rows []string
	for _, a := range got {
		rows = append(rows, a.PermissionID+"/"+a.CommandID+"/"+a.CommandState)
	}
	want := []string{"rFAILED/c0/FAILED", "rCANCELLED/c1/CANCELLED"}
	if !reflect.DeepEqual(rows, want) {
		t.Fatalf("pending: got %v want %v", rows, want)
	}
}

func TestPendingEmpty(t *testing.T) {
	s := open(t, ":memory:")
	asOf, got, err := s.Pending(ctx)
	if err != nil || asOf != 0 || got == nil || len(got) != 0 {
		t.Fatalf("got %d %v %v", asOf, got, err)
	}
}

// --- migration evolution (spec: event-log / Migration evolution) ------------

// schemaVersion is the user_version this release converges to: 001 to 009.
const schemaVersion = 9

// v1db builds the database the previous release left behind: only 001 applied,
// user_version 1, holding a permission whose newest command is FAILED. It goes
// through database/sql so Store.migrate never runs on it.
func v1db(t *testing.T, path string) {
	t.Helper()
	body, err := migrations.ReadFile("migrations/001_init.sql")
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, q := range append([]string{string(body)},
		`INSERT INTO events(ts,type,correlation_id,payload) VALUES('t','command.transitioned','cmd-v1','{"command_id":"cmd-v1","state":"REQUESTED","permission_id":"p1"}')`,
		`INSERT INTO events(ts,type,correlation_id,payload) VALUES('t','command.transitioned','cmd-v1','{"command_id":"cmd-v1","state":"FAILED","permission_id":"p1"}')`,
		`PRAGMA user_version = 1`) {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
}

// schemaOf is every sqlite_master row as one comparable string.
func schemaOf(t *testing.T, s *Store) []string {
	t.Helper()
	rows, err := s.db.Query(`SELECT type||' '||name||' '||COALESCE(sql,'') FROM sqlite_master ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			t.Fatal(err)
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func userVersion(t *testing.T, s *Store) int {
	t.Helper()
	var v int
	if err := s.db.QueryRow(`PRAGMA user_version`).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

func hasObject(t *testing.T, s *Store, name string) bool {
	t.Helper()
	var n int
	if err := s.db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name=?`, name).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n > 0
}

func dumpSchema(ss []string) string { return strings.Join(ss, "\n") }

// TestExistingDatabaseUpgrades: migrate discovers 002 to 005 on its own. Nothing in
// migrate() knows about them; it only reads migrations/*.sql above user_version.
func TestExistingDatabaseUpgrades(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	v1db(t, path)

	s := open(t, path)
	if v := userVersion(t, s); v != schemaVersion {
		t.Fatalf("user_version = %d, want %d: migrate did not discover 002 to 009", v, schemaVersion)
	}
	if hasObject(t, s, "ux_perm_resolved") {
		t.Fatal("ux_perm_resolved survived the upgrade")
	}
	if !hasObject(t, s, "ux_idem_key") {
		t.Fatal("ux_idem_key missing after the upgrade")
	}
	if h, _ := s.Head(ctx); h != 2 {
		t.Fatalf("upgrade lost rows: head = %d, want 2", h)
	}
	if st, _ := s.LatestState(ctx, "cmd-v1"); st != "FAILED" {
		t.Fatalf("state = %q, want FAILED", st)
	}
	// 002 drops one index, never the append-only triggers
	if _, err := s.db.Exec(`UPDATE events SET type='y'`); err == nil {
		t.Fatal("update allowed on an upgraded database")
	}
	if _, err := s.db.Exec(`DELETE FROM events`); err == nil {
		t.Fatal("delete allowed on an upgraded database")
	}
}

// TestFreshConvergesWithUpgraded: 001+002 on an empty file must land on exactly
// the schema an upgraded v1 database lands on.
func TestFreshConvergesWithUpgraded(t *testing.T) {
	dir := t.TempDir()
	old := filepath.Join(dir, "old.db")
	v1db(t, old)
	upgraded := open(t, old)

	fresh := open(t, filepath.Join(dir, "new.db"))
	for i := 0; i < 2; i++ { // so both databases carry sqlite_sequence
		put(t, fresh, "command.transitioned", "s1", "cmd-f", `{"command_id":"cmd-f","state":"FAILED","permission_id":"p1"}`)
	}
	if got, want := userVersion(t, fresh), userVersion(t, upgraded); got != want || got != schemaVersion {
		t.Fatalf("user_version fresh %d upgraded %d, want both %d", got, want, schemaVersion)
	}
	if a, b := schemaOf(t, fresh), schemaOf(t, upgraded); !reflect.DeepEqual(a, b) {
		t.Fatalf("fresh and upgraded schemas differ:\nfresh:\n%s\n\nupgraded:\n%s", dumpSchema(a), dumpSchema(b))
	}
}

// v2db builds the database the release before 003 leaves behind: 001 and 002 applied,
// user_version 2, holding a command that ended FAILED, a prompt and an abort, none with a key.
func v2db(t *testing.T, path string) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var qs []string
	for _, f := range []string{"001_init.sql", "002_scope_perm_resolved.sql"} {
		body, err := migrations.ReadFile("migrations/" + f)
		if err != nil {
			t.Fatal(err)
		}
		qs = append(qs, string(body))
	}
	qs = append(qs,
		`INSERT INTO events(ts,type,project_id,session_id,correlation_id,payload) VALUES('t1','command.transitioned','p','s1','cmd-v2','{"command_id":"cmd-v2","state":"REQUESTED","permission_id":"per_1"}')`,
		`INSERT INTO events(ts,type,project_id,session_id,correlation_id,causation_id,payload) VALUES('t2','command.transitioned','p','s1','cmd-v2',1,'{"command_id":"cmd-v2","state":"FAILED","permission_id":"per_1"}')`,
		`INSERT INTO events(ts,type,session_id,correlation_id,payload) VALUES('t3','node.prompt','s1','op-0000000000000001','{"text":"hi"}')`,
		`INSERT INTO events(ts,type,session_id,correlation_id,payload) VALUES('t4','node.abort','s1','op-0000000000000002','{}')`,
		`PRAGMA user_version = 2`)
	for _, q := range qs {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
}

// rawRows reads every column of every row, NULLs spelled out by quote(), so two reads are
// equal only when the rows are byte for byte equal.
func rawRows(t *testing.T, db *sql.DB) [][8]string {
	t.Helper()
	rows, err := db.Query(`SELECT seq,ts,type,quote(project_id),quote(session_id),quote(correlation_id),quote(causation_id),payload FROM events ORDER BY seq`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out [][8]string
	for rows.Next() {
		var r [8]string
		if err := rows.Scan(&r[0], &r[1], &r[2], &r[3], &r[4], &r[5], &r[6], &r[7]); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// TestUpgradeFromV2WithRows is spec scenarios "Upgrade with rows", "Fresh database converges"
// and "Only 003 is new": a v2 database with rows gains 003 and nothing else.
func TestUpgradeFromV2WithRows(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "v2.db")
	v2db(t, path)
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	before := rawRows(t, raw)
	raw.Close()
	if len(before) != 4 {
		t.Fatalf("fixture has %d rows, want 4", len(before))
	}

	s := open(t, path)
	if v := userVersion(t, s); v != schemaVersion {
		t.Fatalf("user_version = %d after the upgrade, want %d", v, schemaVersion)
	}
	if !hasObject(t, s, "ux_idem_key") {
		t.Fatal("003 did not run: ux_idem_key missing")
	}
	if after := rawRows(t, s.db); !reflect.DeepEqual(before, after) {
		t.Fatalf("existing rows changed:\nbefore %q\nafter  %q", before, after)
	}
	// keyless and keyed appends keep working on the upgraded database
	put(t, s, "node.prompt", "s1", "op-0000000000000003", `{"text":"again"}`)
	put(t, s, "node.prompt", "s1", "op-0000000000000004", `{"text":"keyed","idempotency_key":"k1"}`)
	if _, err := s.Append(ctx, nil, Event{TS: "t", Type: "node.prompt", Payload: []byte(`{"idempotency_key":"k1"}`)}); !errors.Is(err, ErrUnique) {
		t.Fatalf("duplicate key on an upgraded database: %v, want ErrUnique", err)
	}

	fresh := open(t, filepath.Join(dir, "new.db"))
	for i := 0; i < 2; i++ { // so both databases carry sqlite_sequence
		put(t, fresh, "x", "", "", `{}`)
	}
	if a, b := schemaOf(t, fresh), schemaOf(t, s); !reflect.DeepEqual(a, b) {
		t.Fatalf("fresh and upgraded schemas differ:\nfresh:\n%s\n\nupgraded:\n%s", dumpSchema(a), dumpSchema(b))
	}
}

// TestOldMigrationsUnchanged is spec scenario "Files untouched": 001, 002 and 003 are already
// applied to existing databases, so their bytes are frozen. The constants are the sha256 of
// the files as of release 209c5fb (git show, raw bytes).
func TestOldMigrationsUnchanged(t *testing.T) {
	for f, want := range map[string]string{
		"001_init.sql":                "14327a4e5341ee20606a1cd9afefbf5937a32fac6d517ca88450093d3367a6c8",
		"002_scope_perm_resolved.sql": "bf4b2cab7fa6a1358684b03ffe39776085644406c87fa75df59f661fdfb5b4dd",
		"003_idempotency_key.sql":     "e82cd72cba9491966c7f0f4406be5b8c43a67664f17e57395f5fe59eef819b11",
		"004_session_index.sql":       "e58ffb577e40da9bc40f039e1740b76bbf732a2a7ce8fca89e47bf670dbddd93",
		"005_node.sql":                "3ed3105a646178666d4c4a414421220727c3c1d850d56c52d0935d3ab9b1ba2b",
	} {
		body, err := migrations.ReadFile("migrations/" + f)
		if err != nil {
			t.Fatal(err)
		}
		if sum := sha256.Sum256(body); hex.EncodeToString(sum[:]) != want {
			t.Errorf("%s changed: sha256 %x, want %s", f, sum, want)
		}
	}
}

// TestNoReapplication: a v3 database is left alone on reopen.
func TestNoReapplication(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.db")
	s := open(t, path)
	put(t, s, "command.transitioned", "s1", "c", `{"command_id":"c","state":"DISPATCHED","permission_id":"p1"}`)
	before := schemaOf(t, s)
	s.Close()

	s = open(t, path)
	if v := userVersion(t, s); v != schemaVersion {
		t.Fatalf("user_version = %d on reopen, want %d", v, schemaVersion)
	}
	if a := schemaOf(t, s); !reflect.DeepEqual(a, before) {
		t.Fatalf("schema changed on reopen:\n%s", dumpSchema(a))
	}
	if h, _ := s.Head(ctx); h != 1 {
		t.Fatalf("head = %d on reopen, want 1", h)
	}
}

// --- recovery queries (spec: command-lifecycle / Stranded DISPATCHED recovery) -

// TestDispatchedCommandsOnlyNewest: recovery reconciles a command whose NEWEST
// state is DISPATCHED. A command that already moved past DISPATCHED must not
// reappear, or recovery would rewrite a finished command.
func TestDispatchedCommandsOnlyNewest(t *testing.T) {
	s := open(t, ":memory:")
	for _, c := range []struct{ cmd, state string }{
		{"c-dispatched", "DISPATCHED"},
		{"c-requested", "REQUESTED"},
		{"c-acked", "ACKNOWLEDGED"},
		{"c-executing", "EXECUTING"},
		{"c-succeeded", "SUCCEEDED"},
	} {
		transition(t, s, c.cmd, "p-"+c.cmd, "s1", c.state)
	}
	// a second permission whose command left DISPATCHED and came back is the trap:
	// DISPATCHED appears in its history but is not its newest state
	transition(t, s, "c-left", "p-left", "s1", "DISPATCHED")
	transition(t, s, "c-left", "p-left", "s1", "SUCCEEDED")
	transition(t, s, "c-d2", "p-c-d2", "s2", "DISPATCHED") // a second live one, later in the log

	got, err := s.DispatchedCommands(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"c-dispatched", "c-d2"}; !reflect.DeepEqual(ids(got), want) {
		t.Fatalf("dispatched = %v, want %v", ids(got), want)
	}
	if !strings.Contains(string(got[0].Payload), `"p-c-dispatched"`) || got[0].SessionID != "s1" {
		t.Fatalf("recovery needs the permission and session too: %+v payload %s", got[0], got[0].Payload)
	}
	if got[1].SessionID != "s2" {
		t.Fatalf("second dispatched command session = %q, want s2", got[1].SessionID)
	}
	if got, err := open(t, ":memory:").DispatchedCommands(ctx); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("empty: %v %v", got, err)
	}
}

func ids(evs []Event) []string {
	out := []string{}
	for _, e := range evs {
		out = append(out, e.CorrelationID)
	}
	return out
}

// OpenCommands returns the NEWEST transition row of every command of the session whose
// own newest state is non-terminal (spec: event-log / Open commands query).

// TestOpenCommandsTwoOpen: two open commands and one settled command on one session.
func TestOpenCommandsTwoOpen(t *testing.T) {
	s := open(t, ":memory:")
	transition(t, s, "cA", "pA", "s1", "REQUESTED")
	transition(t, s, "cA", "pA", "s1", "ACKNOWLEDGED")
	transition(t, s, "cB", "pB", "s1", "REQUESTED")
	transition(t, s, "cC", "pC", "s1", "REQUESTED")
	transition(t, s, "cC", "pC", "s1", "SUCCEEDED")

	got, err := s.OpenCommands(ctx, "s1")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"cA", "cB"}; !reflect.DeepEqual(ids(got), want) {
		t.Fatalf("open = %v, want %v", ids(got), want)
	}
	if want := []int64{2, 3}; !reflect.DeepEqual(seqs(got), want) {
		t.Fatalf("seqs = %v, want %v (ascending)", seqs(got), want)
	}
}

// TestOpenCommandsZeroAndOtherSession: nothing open on s1 is an empty non-nil slice,
// whatever is open on another session.
func TestOpenCommandsZeroAndOtherSession(t *testing.T) {
	s := open(t, ":memory:")
	transition(t, s, "cA", "pA", "s1", "REQUESTED")
	transition(t, s, "cA", "pA", "s1", "CANCELLED")
	transition(t, s, "cD", "pD", "s2", "REQUESTED")

	got, err := s.OpenCommands(ctx, "s1")
	if err != nil || got == nil || len(got) != 0 {
		t.Fatalf("s1: got %v %v, want empty non-nil", got, err)
	}
	if got, err := s.OpenCommands(ctx, "s2"); err != nil || !reflect.DeepEqual(ids(got), []string{"cD"}) {
		t.Fatalf("s2: got %v %v, want [cD]", ids(got), err)
	}
	if got, err := open(t, ":memory:").OpenCommands(ctx, "s1"); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("empty log: got %v %v", got, err)
	}
}

// TestOpenCommandsLatestRowOnly: a command with several transitions appears once,
// as its newest row, and ordering follows that row's seq, not creation order.
func TestOpenCommandsLatestRowOnly(t *testing.T) {
	s := open(t, ":memory:")
	transition(t, s, "cA", "pA", "s1", "REQUESTED") // seq 1
	transition(t, s, "cB", "pB", "s1", "REQUESTED") // seq 2
	for _, st := range []string{"ACCEPTED", "DISPATCHED", "ACKNOWLEDGED"} {
		transition(t, s, "cA", "pA", "s1", st) // cA newest = seq 5
	}

	got, err := s.OpenCommands(ctx, "s1")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"cB", "cA"}; !reflect.DeepEqual(ids(got), want) {
		t.Fatalf("open = %v, want %v (by newest row seq)", ids(got), want)
	}
	if want := []int64{2, 5}; !reflect.DeepEqual(seqs(got), want) {
		t.Fatalf("seqs = %v, want %v", seqs(got), want)
	}
	if !strings.Contains(string(got[1].Payload), `"ACKNOWLEDGED"`) {
		t.Fatalf("cA row is not its newest: %s", got[1].Payload)
	}
}

// TestOpenCommandsIgnoresOtherEventTypes (added): a later non-transition event that
// carries the command's correlation id must not hide the command's newest transition.
func TestOpenCommandsIgnoresOtherEventTypes(t *testing.T) {
	s := open(t, ":memory:")
	transition(t, s, "cA", "pA", "s1", "REQUESTED")
	put(t, s, "node.note", "s1", "cA", `{}`)

	got, err := s.OpenCommands(ctx, "s1")
	if err != nil || !reflect.DeepEqual(ids(got), []string{"cA"}) {
		t.Fatalf("got %v %v, want [cA]", ids(got), err)
	}
}

// TestFindNonTerminalCommand is the Approve-time half of the invariant the
// database used to hold: at most one NON-TERMINAL command per permission. A
// command that reached a terminal state (FAILED, CANCELLED, REJECTED,
// SUCCEEDED) does not block a retry; one still running does.
func TestFindNonTerminalCommand(t *testing.T) {
	s := open(t, ":memory:")
	for _, st := range []string{"REQUESTED", "ACCEPTED", "ACKNOWLEDGED", "EXECUTING", "DISPATCHED"} {
		transition(t, s, "live", "p-live", "s1", st)
		id, ok, err := s.FindNonTerminalCommand(ctx, "p-live")
		if err != nil || !ok || id != "live" {
			t.Fatalf("%s: got %q %v %v, want live", st, id, ok, err)
		}
	}
	for _, st := range []string{"SUCCEEDED", "REJECTED", "FAILED", "CANCELLED"} {
		transition(t, s, "done-"+st, "p-done-"+st, "s1", st)
		if id, ok, err := s.FindNonTerminalCommand(ctx, "p-done-"+st); err != nil || ok {
			t.Fatalf("%s: got %q %v %v, want none", st, id, ok, err)
		}
	}
	// newest state decides: FAILED-then-a-new-live-command is live again
	transition(t, s, "old", "p-retry", "s1", "FAILED")
	if _, ok, _ := s.FindNonTerminalCommand(ctx, "p-retry"); ok {
		t.Fatal("a FAILED command blocked a retry")
	}
	transition(t, s, "new", "p-retry", "s1", "REQUESTED")
	if id, ok, _ := s.FindNonTerminalCommand(ctx, "p-retry"); !ok || id != "new" {
		t.Fatalf("retry: got %q %v, want new", id, ok)
	}
	if _, ok, err := s.FindNonTerminalCommand(ctx, "p-unknown"); err != nil || ok {
		t.Fatalf("unknown permission: ok=%v err=%v", ok, err)
	}
}

func TestSessionStatus(t *testing.T) {
	s := open(t, ":memory:")
	status := func(sid, typ string) {
		put(t, s, "provider.session.status", sid, "", `{"session_id":"`+sid+`","raw":{"status":{"type":"`+typ+`"}}}`)
	}
	status("s1", "busy")
	status("s2", "busy")
	status("s1", "idle") // latest per session wins
	// other event types are ignored
	put(t, s, "provider.permission.asked", "s3", "", `{"session_id":"s3","permission_id":"p","raw":{"status":{"type":"busy"}}}`)
	asOf, got, err := s.SessionStatus(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if asOf != 4 || !reflect.DeepEqual(got, map[string]string{"s1": "idle", "s2": "busy"}) {
		t.Fatalf("got %d %v", asOf, got)
	}
	if asOf, got, err := open(t, ":memory:").SessionStatus(ctx); err != nil || asOf != 0 || got == nil || len(got) != 0 {
		t.Fatalf("empty: %d %v %v", asOf, got, err)
	}
}

// --- idempotency key (spec: event-log / Idempotency index, Read by idempotency key) ---

// putSeq is put returning the new row's seq.
func putSeq(t *testing.T, s *Store, typ, sid, corr, payload string) int64 {
	t.Helper()
	seq, err := s.Append(ctx, nil, Event{TS: "t", Type: typ, SessionID: sid, CorrelationID: corr, Payload: []byte(payload)})
	if err != nil {
		t.Fatal(err)
	}
	return seq
}

// TestFindByIdempotencyKey: the origin row of a key, whatever its type; a key nobody used,
// the empty key, a different case, a prefix and a key nested deeper in the payload are all
// "not found" with a nil error.
func TestFindByIdempotencyKey(t *testing.T) {
	s := open(t, ":memory:")
	putSeq(t, s, "x", "", "", `{}`) // a keyless row first, so "first row" is never the answer
	req := putSeq(t, s, "command.transitioned", "s1", "cmd-1", `{"command_id":"cmd-1","state":"REQUESTED","idempotency_key":"k-req"}`)
	prompt := putSeq(t, s, "node.prompt", "s1", "op-0000000000000001", `{"text":"hi","idempotency_key":"k-prompt"}`)
	abort := putSeq(t, s, "node.abort", "s2", "op-0000000000000002", `{"idempotency_key":"k-abort"}`)
	putSeq(t, s, "node.error", "s1", "op-0000000000000001", `{"error":"boom"}`)
	putSeq(t, s, "provider.permission.asked", "s1", "", `{"raw":{"idempotency_key":"k-nested"}}`)
	for _, c := range []struct {
		key  string
		seq  int64
		typ  string
		sid  string
		corr string
	}{
		{"k-req", req, "command.transitioned", "s1", "cmd-1"},
		{"k-prompt", prompt, "node.prompt", "s1", "op-0000000000000001"},
		{"k-abort", abort, "node.abort", "s2", "op-0000000000000002"},
	} {
		got, ok, err := s.FindByIdempotencyKey(ctx, c.key)
		if err != nil || !ok || got.Seq != c.seq || got.Type != c.typ || got.SessionID != c.sid || got.CorrelationID != c.corr {
			t.Fatalf("%s: got %+v ok=%v err=%v, want seq %d %s", c.key, got, ok, err, c.seq, c.typ)
		}
		if !strings.Contains(string(got.Payload), `"idempotency_key":"`+c.key+`"`) {
			t.Fatalf("%s: payload %s", c.key, got.Payload)
		}
	}
	for _, key := range []string{"unknown", "", "K-REQ", "k-re", "k-req ", "k-nested"} {
		got, ok, err := s.FindByIdempotencyKey(ctx, key)
		if err != nil || ok || got.Seq != 0 {
			t.Fatalf("%q: got %+v ok=%v err=%v, want not found", key, got, ok, err)
		}
	}
}

// TestIdempotencyKeyUnique: a second row with a used key is ErrUnique, alone and inside a
// transaction (which then leaves no row); rows without a key never collide. The empty string
// IS a key to the index, which is why writers omit the field instead of writing "".
func TestIdempotencyKeyUnique(t *testing.T) {
	s := open(t, ":memory:")
	// the duplicate differs from the first row in everything but the key (type, ts, session)
	appendKey := func(tx *sql.Tx, key string) error {
		_, err := s.Append(ctx, tx, Event{TS: "t2", Type: "node.abort", SessionID: "s9", Payload: []byte(`{"idempotency_key":"` + key + `"}`)})
		return err
	}
	dup := func(tx *sql.Tx) error { return appendKey(tx, "k1") }
	put(t, s, "node.prompt", "s1", "op-1", `{"text":"hi","idempotency_key":"k1"}`)
	if err := dup(nil); !errors.Is(err, ErrUnique) {
		t.Fatalf("autocommit duplicate: %v, want ErrUnique", err)
	}
	if h, _ := s.Head(ctx); h != 1 {
		t.Fatalf("head %d after a rejected duplicate, want 1", h)
	}

	tx, err := s.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Append(ctx, tx, Event{TS: "t", Type: "x", Payload: []byte(`{}`)}); err != nil {
		t.Fatal(err)
	}
	if err := dup(tx); !errors.Is(err, ErrUnique) {
		t.Fatalf("in-tx duplicate: %v, want ErrUnique", err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if h, _ := s.Head(ctx); h != 1 {
		t.Fatalf("head %d after the rolled-back tx, want 1: it left a row", h)
	}

	put(t, s, "node.prompt", "s1", "op-2", `{"text":"hi","idempotency_key":"k2"}`) // another key
	put(t, s, "node.prompt", "s1", "op-3", `{"text":"hi","idempotency_key":"K1"}`) // case differs
	for i := 0; i < 5; i++ {
		put(t, s, "x", "", "", `{}`)
		put(t, s, "x", "", "", `{"idempotency_key":null}`)
	}
	if err := appendKey(nil, ""); err != nil {
		t.Fatal(err)
	}
	if err := appendKey(nil, ""); !errors.Is(err, ErrUnique) {
		t.Fatalf("two empty-string keys: %v, want ErrUnique (writers must omit the field)", err)
	}
	if h, _ := s.Head(ctx); h != 14 {
		t.Fatalf("head %d, want 14 (k1 + k2 + K1 + 10 keyless + empty key)", h)
	}
}

// TestFindByIdempotencyKeyPlan: the lookup is a SEARCH on ux_idem_key, never a table scan
// (an aliased scan reads "SCAN x", so any SCAN step fails).
func TestFindByIdempotencyKeyPlan(t *testing.T) {
	got := plan(t, open(t, ":memory:"), qByKey, "k")
	t.Logf("plan: %q", got)
	indexed := false
	for _, d := range got {
		indexed = indexed || (strings.HasPrefix(d, "SEARCH") && strings.Contains(d, "ux_idem_key"))
		if strings.HasPrefix(d, "SCAN") {
			t.Errorf("unexpected scan: %q", d)
		}
	}
	if !indexed {
		t.Fatalf("plan is not a SEARCH on ux_idem_key: %q", got)
	}
}

// TestIdempotencyIndexShape: ux_idem_key is UNIQUE and partial (keyless rows are not indexed),
// read back from SQLite's own catalogue rather than from the migration text.
func TestIdempotencyIndexShape(t *testing.T) {
	var unique, partial int
	err := open(t, ":memory:").db.QueryRow(`SELECT "unique", partial FROM pragma_index_list('events') WHERE name='ux_idem_key'`).Scan(&unique, &partial)
	if err != nil || unique != 1 || partial != 1 {
		t.Fatalf("ux_idem_key unique=%d partial=%d err=%v, want a unique partial index", unique, partial, err)
	}
}

// v3db builds the database the release before 004 leaves behind: 001, 002 and 003 applied,
// user_version 3, holding unstamped rows, a stamped one and a keyed prompt.
func v3db(t *testing.T, path string) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var qs []string
	for _, f := range []string{"001_init.sql", "002_scope_perm_resolved.sql", "003_idempotency_key.sql"} {
		body, err := migrations.ReadFile("migrations/" + f)
		if err != nil {
			t.Fatal(err)
		}
		qs = append(qs, string(body))
	}
	qs = append(qs,
		`INSERT INTO events(ts,type,session_id,correlation_id,payload) VALUES('t1','node.prompt','s1','op-0000000000000001','{"text":"hi"}')`,
		`INSERT INTO events(ts,type,project_id,session_id,payload) VALUES('t2','provider.permission.asked','p','s1','{"permission_id":"per_1"}')`,
		`INSERT INTO events(ts,type,session_id,correlation_id,payload) VALUES('t3','node.prompt','s1','op-0000000000000002','{"text":"keyed","idempotency_key":"k0"}')`,
		`PRAGMA user_version = 3`)
	for _, q := range qs {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
}

// TestUpgradeFromV3WithRows is spec scenarios "Upgrade with rows", "Only 004 is new" and
// "Old rows untouched": a v3 database with rows gains 004 and nothing else.
func TestUpgradeFromV3WithRows(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "v3.db")
	v3db(t, path)
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	before := rawRows(t, raw)
	raw.Close()
	if len(before) != 3 {
		t.Fatalf("fixture has %d rows, want 3", len(before))
	}

	s := open(t, path)
	if v := userVersion(t, s); v != schemaVersion {
		t.Fatalf("user_version = %d after the upgrade, want %d", v, schemaVersion)
	}
	if !hasObject(t, s, "ix_session") {
		t.Fatal("004 did not run: ix_session missing")
	}
	if after := rawRows(t, s.db); !reflect.DeepEqual(before, after) {
		t.Fatalf("existing rows changed:\nbefore %q\nafter  %q", before, after)
	}
	if _, err := s.Append(ctx, nil, Event{TS: "t", Type: "node.prompt", SessionID: "s1", ProjectID: "A", Payload: []byte(`{}`)}); err != nil {
		t.Fatal(err)
	}
	if got, err := s.SessionProject(ctx, "s1"); err != nil || got != "A" {
		t.Fatalf("SessionProject = %q, %v, want A", got, err)
	}
	if _, err := s.Append(ctx, nil, Event{TS: "t", Type: "node.prompt", Payload: []byte(`{"idempotency_key":"k0"}`)}); !errors.Is(err, ErrUnique) {
		t.Fatalf("duplicate key on an upgraded database: %v, want ErrUnique", err)
	}

	fresh := open(t, filepath.Join(dir, "new.db"))
	for i := 0; i < 2; i++ { // so both databases carry sqlite_sequence
		put(t, fresh, "x", "", "", `{}`)
	}
	if a, b := schemaOf(t, fresh), schemaOf(t, s); !reflect.DeepEqual(a, b) {
		t.Fatalf("fresh and upgraded schemas differ:\nfresh:\n%s\n\nupgraded:\n%s", dumpSchema(a), dumpSchema(b))
	}
}

// TestUpgradeFromV4WithRows is spec scenarios "Upgrade from v4" and "Upgrade with rows": a v4
// database with rows gains the node row once, rows stay byte-identical, a reopen keeps the id.
func TestUpgradeFromV4WithRows(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "v4.db")
	v3db(t, path)
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`CREATE INDEX ix_session ON events(session_id, seq); PRAGMA user_version = 4`); err != nil {
		t.Fatal(err)
	}
	before := rawRows(t, raw)
	raw.Close()

	s := open(t, path)
	if v := userVersion(t, s); v != schemaVersion {
		t.Fatalf("user_version = %d, want %d", v, schemaVersion)
	}
	id, err := s.NodeID(ctx)
	if err != nil || id == "" {
		t.Fatalf("NodeID = %q, %v", id, err)
	}
	if after := rawRows(t, s.db); !reflect.DeepEqual(before, after) {
		t.Fatalf("rows changed:\nbefore %q\nafter  %q", before, after)
	}
	put(t, s, "x", "", "", `{}`)
	s.Close()
	s = open(t, path)
	if id2, _ := s.NodeID(ctx); id2 != id {
		t.Fatalf("node_id %q after reopen, want %q", id2, id)
	}
	fresh := open(t, filepath.Join(dir, "new.db"))
	put(t, fresh, "x", "", "", `{}`)
	put(t, fresh, "x", "", "", `{}`)
	if a, b := schemaOf(t, fresh), schemaOf(t, s); !reflect.DeepEqual(a, b) {
		t.Fatalf("fresh and upgraded schemas differ:\n%s\n\n%s", dumpSchema(a), dumpSchema(b))
	}
}

// TestUpgradeFromV5WithRows: a v5 database with events and a node row gains 006 only; rows and
// node_id stay, appends work, and a fresh database converges to the same schema.
func TestUpgradeFromV5WithRows(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "v5.db")
	v3db(t, path)
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	var qs []string
	for _, f := range []string{"004_session_index.sql", "005_node.sql"} {
		body, err := migrations.ReadFile("migrations/" + f)
		if err != nil {
			t.Fatal(err)
		}
		qs = append(qs, string(body))
	}
	qs = append(qs, `INSERT INTO node(id,node_id,created_at) VALUES(1,'node-v5','t')`, `PRAGMA user_version = 5`)
	for _, q := range qs {
		if _, err := raw.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	before := rawRows(t, raw)
	raw.Close()

	s := open(t, path)
	if v := userVersion(t, s); v != schemaVersion {
		t.Fatalf("user_version = %d, want %d", v, schemaVersion)
	}
	if id, err := s.NodeID(ctx); err != nil || id != "node-v5" {
		t.Fatalf("NodeID = %q, %v, want node-v5", id, err)
	}
	if after := rawRows(t, s.db); !reflect.DeepEqual(before, after) {
		t.Fatalf("rows changed:\nbefore %q\nafter  %q", before, after)
	}
	put(t, s, "x", "", "", `{}`)
	fresh := open(t, filepath.Join(dir, "new.db"))
	put(t, fresh, "x", "", "", `{}`)
	put(t, fresh, "x", "", "", `{}`)
	if a, b := schemaOf(t, fresh), schemaOf(t, s); !reflect.DeepEqual(a, b) {
		t.Fatalf("fresh and upgraded schemas differ:\n%s\n\n%s", dumpSchema(a), dumpSchema(b))
	}
}

// TestCredentialTableTriggers: events stays append-only; credential rows are updatable.
func TestCredentialTableTriggers(t *testing.T) {
	s := open(t, ":memory:")
	put(t, s, "x", "", "", `{}`)
	for _, q := range []string{`UPDATE events SET type='y'`, `DELETE FROM events`} {
		if _, err := s.db.Exec(q); err == nil {
			t.Errorf("%s was accepted", q)
		}
	}
	if _, err := s.db.Exec(`INSERT INTO credential(id,name,hash,created_at) VALUES('i','n','h',1)`); err != nil {
		t.Fatalf("credential INSERT: %v", err)
	}
	if _, err := s.db.Exec(`UPDATE credential SET last_used_at=2 WHERE id='i'`); err != nil {
		t.Fatalf("credential UPDATE: %v", err)
	}
}

// TestNodeTableTriggers: the append-only triggers guard events only; node stays updatable.
func TestNodeTableTriggers(t *testing.T) {
	s := open(t, ":memory:")
	put(t, s, "x", "", "", `{}`)
	for _, q := range []string{`UPDATE events SET type='y'`, `DELETE FROM events`} {
		if _, err := s.db.Exec(q); err == nil {
			t.Errorf("%s was accepted", q)
		}
	}
	if _, err := s.db.Exec(`UPDATE node SET pid=1 WHERE id=1`); err != nil {
		t.Fatalf("node UPDATE: %v", err)
	}
}

func putP(t *testing.T, s *Store, sid, project string) {
	t.Helper()
	if _, err := s.Append(ctx, nil, Event{TS: "t", Type: "x", ProjectID: project, SessionID: sid, Payload: []byte(`{}`)}); err != nil {
		t.Fatal(err)
	}
}

// TestSessionProject: newest non-null project of the session wins (A seq 3, NULL seq 5,
// B seq 7 -> B); an unknown or never-stamped session is "" without error.
func TestSessionProject(t *testing.T) {
	s := open(t, ":memory:")
	putP(t, s, "other", "Z") // 1
	putP(t, s, "s1", "")     // 2
	putP(t, s, "s1", "A")    // 3
	putP(t, s, "null", "")   // 4
	putP(t, s, "s1", "")     // 5
	putP(t, s, "other", "Y") // 6
	putP(t, s, "s1", "B")    // 7
	putP(t, s, "s1", "")     // 8
	for sid, want := range map[string]string{"s1": "B", "other": "Y", "null": "", "missing": ""} {
		if got, err := s.SessionProject(ctx, sid); err != nil || got != want {
			t.Errorf("SessionProject(%q) = %q, %v, want %q", sid, got, err, want)
		}
	}
}

// TestSessionProjectPlan: the lookup is a SEARCH on ix_session; no scan, no temp b-tree.
func TestSessionProjectPlan(t *testing.T) {
	got := plan(t, open(t, ":memory:"), qSessionProject, "s1")
	t.Logf("plan: %q", got)
	indexed := false
	for _, d := range got {
		indexed = indexed || (strings.HasPrefix(d, "SEARCH") && strings.Contains(d, "ix_session"))
		if strings.HasPrefix(d, "SCAN") || strings.Contains(d, "TEMP B-TREE") {
			t.Errorf("unexpected plan step: %q", d)
		}
	}
	if !indexed {
		t.Fatalf("plan is not a SEARCH on ix_session: %q", got)
	}
}

// TestOpenCommandsPlan: the session_id equality is a SEARCH on ix_session, not a table scan.
func TestOpenCommandsPlan(t *testing.T) {
	got := plan(t, open(t, ":memory:"), qOpenCommands, "s1")
	t.Logf("plan: %q", got)
	indexed := false
	for _, d := range got {
		indexed = indexed || (strings.HasPrefix(d, "SEARCH") && strings.Contains(d, "ix_session"))
	}
	if !indexed {
		t.Fatalf("plan does not SEARCH ix_session: %q", got)
	}
}

// putT appends one command.transitioned row of sessionID whose ts is its state, so the
// ts order and the seq order agree.
func putT(t *testing.T, s *Store, sid, corr, state string) {
	t.Helper()
	putTP(t, s, "", sid, corr, state)
}

// putTP is putT with a project id. A "" projectID is stored as NULL, so putTP with it is
// exactly putT; the project-scoped read needs rows that do carry one.
func putTP(t *testing.T, s *Store, projectID, sid, corr, state string) {
	t.Helper()
	p := `{"command_id":"` + corr + `","state":"` + state + `","permission_id":"p1"}`
	if _, err := s.Append(ctx, nil, Event{TS: state, Type: "command.transitioned", ProjectID: projectID, SessionID: sid, CorrelationID: corr, Payload: []byte(p)}); err != nil {
		t.Fatal(err)
	}
}

// TestSessionTransitions: EVERY command.transitioned row of the session, terminal ones
// included, ascending by seq. The caller rebuilds each command from its own complete group
// of rows, so the newest-row-per-command shape of qOpenCommands would leave every command
// with a single row and created_at == updated_at. An unknown session is empty, never nil.
func TestSessionTransitions(t *testing.T) {
	s := open(t, ":memory:")
	putT(t, s, "s1", "cmd-a", "REQUESTED")    // 1
	putT(t, s, "s1", "cmd-b", "REQUESTED")    // 2
	putT(t, s, "s1", "cmd-a", "DISPATCHED")   // 3
	putT(t, s, "other", "cmd-x", "SUCCEEDED") // 4 another session
	putT(t, s, "s1", "cmd-a", "SUCCEEDED")    // 5 terminal row is kept
	putT(t, s, "s1", "cmd-b", "FAILED")       // 6 terminal row is kept
	got, err := s.SessionTransitions(ctx, "s1")
	if err != nil || got == nil || !reflect.DeepEqual(seqs(got), []int64{1, 2, 3, 5, 6}) {
		t.Fatalf("SessionTransitions(s1) = %v, %v, want every row of s1 ascending [1 2 3 5 6]", seqs(got), err)
	}
	for i, e := range got {
		if e.SessionID != "s1" || e.Type != "command.transitioned" {
			t.Errorf("row %d is %s/%s, not a transition of s1", e.Seq, e.SessionID, e.Type)
		}
		if e.Seq >= 5 && i < 2 {
			t.Errorf("row %d out of order", e.Seq)
		}
	}
	if empty, err := s.SessionTransitions(ctx, "missing"); err != nil || empty == nil || len(empty) != 0 {
		t.Fatalf("an unknown session is an empty non-nil slice, got %v, %v", empty, err)
	}
}

// TestSessionTransitionsPlan: the session_id equality is a SEARCH on ix_session, not a scan.
func TestSessionTransitionsPlan(t *testing.T) {
	got := plan(t, open(t, ":memory:"), qSessionTransitions, "s1")
	t.Logf("plan: %q", got)
	indexed := false
	for _, d := range got {
		indexed = indexed || (strings.HasPrefix(d, "SEARCH") && strings.Contains(d, "ix_session"))
	}
	if !indexed {
		t.Fatalf("plan does not SEARCH ix_session: %q", got)
	}
}

// TestSessionKnown: a session is known once ANY row carries its id, transition row or not,
// and unknown otherwise.
func TestSessionKnown(t *testing.T) {
	s := open(t, ":memory:")
	putP(t, s, "s1", "prj-1") // 1 no command.transitioned row, still known
	if known, err := s.SessionKnown(ctx, "s1"); err != nil || !known {
		t.Fatalf("SessionKnown(s1) = %v, %v, want true", known, err)
	}
	for _, sid := range []string{"s2", "", "s-1"} {
		if known, err := s.SessionKnown(ctx, sid); err != nil || known {
			t.Errorf("SessionKnown(%q) = %v, %v, want false", sid, known, err)
		}
	}
}

// TestProjectTransitions: EVERY command.transitioned row carrying the project id, terminal ones
// included and across every session of that project, ascending by seq — the same shape as
// TestSessionTransitions, so commands.ViewOf still sees a complete group per command. Rows
// with a NULL project id (stored "") belong to no project and are never returned, and an
// unknown project is an empty non-nil slice.
func TestProjectTransitions(t *testing.T) {
	s := open(t, ":memory:")
	putTP(t, s, "prj-1", "s1", "cmd-a", "REQUESTED")  // 1
	putTP(t, s, "prj-1", "s2", "cmd-b", "REQUESTED")  // 2 another session, same project
	putTP(t, s, "prj-2", "s1", "cmd-x", "SUCCEEDED")  // 3 another project
	putTP(t, s, "", "s1", "cmd-n", "SUCCEEDED")       // 4 no project at all
	putTP(t, s, "prj-1", "s1", "cmd-a", "SUCCEEDED")  // 5 terminal row is kept
	putTP(t, s, "prj-1", "s2", "cmd-b", "DISPATCHED") // 6 open row is kept
	got, err := s.ProjectTransitions(ctx, "prj-1")
	if err != nil || got == nil || !reflect.DeepEqual(seqs(got), []int64{1, 2, 5, 6}) {
		t.Fatalf("ProjectTransitions(prj-1) = %v, %v, want every row of prj-1 ascending [1 2 5 6]", seqs(got), err)
	}
	for i, e := range got {
		if e.ProjectID != "prj-1" || e.Type != "command.transitioned" {
			t.Errorf("row %d is %s/%s, not a transition of prj-1", e.Seq, e.ProjectID, e.Type)
		}
		if i > 0 && e.Seq <= got[i-1].Seq {
			t.Errorf("row %d is out of order", e.Seq)
		}
	}
	if empty, err := s.ProjectTransitions(ctx, "missing"); err != nil || empty == nil || len(empty) != 0 {
		t.Fatalf("an unknown project is an empty non-nil slice, got %v, %v", empty, err)
	}
}

// TestProjectKnown: a project is known once ANY row carries its id, transition row or not,
// and unknown otherwise. It is the same weak-but-honest notion SessionKnown uses: there is
// no projects table, so "known" only means the log has carried this id at least once.
func TestProjectKnown(t *testing.T) {
	s := open(t, ":memory:")
	putP(t, s, "s1", "prj-1") // 1 no command.transitioned row, still known
	if known, err := s.ProjectKnown(ctx, "prj-1"); err != nil || !known {
		t.Fatalf("ProjectKnown(prj-1) = %v, %v, want true", known, err)
	}
	for _, pid := range []string{"prj-2", "", "s1"} {
		if known, err := s.ProjectKnown(ctx, pid); err != nil || known {
			t.Errorf("ProjectKnown(%q) = %v, %v, want false", pid, known, err)
		}
	}
}

// TestOpenAllCommandsOrderedBySeqNeverNil: every session's non-terminal commands, as their
// newest row, ordered by that row's seq; an empty log is an empty non-nil slice.
func TestOpenAllCommandsOrderedBySeqNeverNil(t *testing.T) {
	s := open(t, ":memory:")
	if got, err := s.OpenAllCommands(ctx); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("empty log: got %v %v, want empty non-nil", got, err)
	}
	transition(t, s, "cA", "pA", "s1", "REQUESTED")  // seq 1
	transition(t, s, "cB", "pB", "s2", "REQUESTED")  // seq 2
	transition(t, s, "cC", "pC", "s1", "REQUESTED")  // seq 3
	transition(t, s, "cC", "pC", "s1", "FAILED")     // seq 4: settled
	transition(t, s, "cA", "pA", "s1", "ACCEPTED")   // seq 5: cA newest
	transition(t, s, "cD", "pD", "s3", "REQUESTED")  // seq 6
	transition(t, s, "cD", "pD", "s3", "DISPATCHED") // seq 7
	transition(t, s, "cE", "pE", "s2", "REQUESTED")  // seq 8
	transition(t, s, "cE", "pE", "s2", "CANCELLED")  // seq 9: settled
	got, err := s.OpenAllCommands(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"cB", "cA", "cD"}; !reflect.DeepEqual(ids(got), want) {
		t.Fatalf("open = %v, want %v", ids(got), want)
	}
	if want := []int64{2, 5, 7}; !reflect.DeepEqual(seqs(got), want) {
		t.Fatalf("seqs = %v, want %v (ascending)", seqs(got), want)
	}
}

func TestAppendStoresProvider(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "p.db"))
	if _, err := s.Append(ctx, nil, Event{TS: "t", Type: "x", SessionID: "s1", Provider: "claude", Payload: []byte(`{}`)}); err != nil {
		t.Fatal(err)
	}
	b, err := s.Append(ctx, nil, Event{TS: "t", Type: "x", SessionID: "s1", Payload: []byte(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.Read(ctx, 0)
	if err != nil || len(got) != 2 {
		t.Fatalf("read: %v %v", got, err)
	}
	if got[0].Provider != "claude" || got[1].Provider != "" {
		t.Fatalf("providers = %q %q, want claude and empty", got[0].Provider, got[1].Provider)
	}
	var isNull bool
	if err := s.db.QueryRow(`SELECT provider IS NULL FROM events WHERE seq=?`, b).Scan(&isNull); err != nil || !isNull {
		t.Fatalf("empty provider stored as NULL = %v, %v", isNull, err)
	}
}

func TestSessionProvidersNewestWins(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "p.db"))
	for _, e := range []Event{
		{SessionID: "s1", Provider: "opencode"},
		{SessionID: "s1", Provider: "claude"},
		{SessionID: "s1"},
		{SessionID: "s2"},
		{SessionID: "s2"},
	} {
		e.TS, e.Type, e.Payload = "t", "x", []byte(`{}`)
		if _, err := s.Append(ctx, nil, e); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.SessionProviders(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]string{"s1": "claude"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("SessionProviders = %v, want %v (newest provider wins, s2 absent)", got, want)
	}
}

func TestMigration008OnExistingLog(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v7.db")
	s := open(t, path)
	if _, err := s.Append(ctx, nil, Event{TS: "t", Type: "x", SessionID: "s1", Payload: []byte(`{}`)}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`DROP TABLE projects; ALTER TABLE events DROP COLUMN provider; PRAGMA user_version = 7`); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s = open(t, path)
	if v := userVersion(t, s); v != schemaVersion {
		t.Fatalf("user_version = %d, want %d", v, schemaVersion)
	}
	got, err := s.Read(ctx, 0)
	if err != nil || len(got) != 1 || got[0].Provider != "" || got[0].SessionID != "s1" {
		t.Fatalf("old row after 007 to 008: %v %v", got, err)
	}
}
