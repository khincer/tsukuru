package events

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"strconv"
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
	if id, ok, _ := s.OpenCommandForSession(ctx, "s1"); !ok || id != "c1" {
		t.Fatalf("open %q %v", id, ok)
	}
	put("FAILED")
	if _, ok, _ := s.OpenCommandForSession(ctx, "s1"); ok {
		t.Fatal("terminal command reported open")
	}
}

func TestAppendUniqueSentinel(t *testing.T) {
	s := open(t, ":memory:")
	accept := func() error {
		p := `{"command_id":"c","state":"ACCEPTED","permission_id":"p1"}`
		_, err := s.Append(ctx, nil, Event{TS: "t", Type: "command.transitioned", SessionID: "s1", CorrelationID: "c", Payload: []byte(p)})
		return err
	}
	if err := accept(); err != nil {
		t.Fatal(err)
	}
	if err := accept(); !errors.Is(err, ErrUnique) {
		t.Fatalf("duplicate ACCEPTED: got %v, want ErrUnique", err)
	}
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
	for i, st := range []string{"SUCCEEDED", "REJECTED", "FAILED", "CANCELLED"} {
		pid := "t" + st
		asked(t, s, pid, "s2", `{}`)
		transition(t, s, "c"+strconv.Itoa(i), pid, "s2", "REQUESTED")
		transition(t, s, "c"+strconv.Itoa(i), pid, "s2", st) // terminal command: excluded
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

func TestPendingEmpty(t *testing.T) {
	s := open(t, ":memory:")
	asOf, got, err := s.Pending(ctx)
	if err != nil || asOf != 0 || got == nil || len(got) != 0 {
		t.Fatalf("got %d %v %v", asOf, got, err)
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
