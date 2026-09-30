package events

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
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
