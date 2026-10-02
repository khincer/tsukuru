package events

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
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
// application invariant only once Approve checks FindNonTerminalCommand.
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
	// ErrUnique has no index behind it any more, but its mapping must stay
	// narrow: a CHECK violation is not a unique violation.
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

// schemaVersion is the user_version this release converges to: 001 plus 002.
const schemaVersion = 2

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

// TestExistingDatabaseUpgrades: migrate discovers 002 on its own. Nothing in
// migrate() knows about 002; it only reads migrations/*.sql above user_version.
func TestExistingDatabaseUpgrades(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	v1db(t, path)

	s := open(t, path)
	if v := userVersion(t, s); v != schemaVersion {
		t.Fatalf("user_version = %d, want %d: migrate did not discover 002", v, schemaVersion)
	}
	if hasObject(t, s, "ux_perm_resolved") {
		t.Fatal("ux_perm_resolved survived the upgrade")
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

// TestNoReapplication: a v2 database is left alone on reopen.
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
