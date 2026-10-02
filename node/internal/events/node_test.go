package events

import (
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeClock pins s.now to a settable instant and returns it.
func fakeClock(s *Store) *time.Time {
	now := time.UnixMilli(1_700_000_000_000)
	s.now = func() time.Time { return now }
	return &now
}

func lease(t *testing.T, s *Store) (instance string, pid int, hb int64) {
	t.Helper()
	var i *string
	var p, h *int64
	if err := s.db.QueryRow(`SELECT instance_id, pid, heartbeat_at FROM node`).Scan(&i, &p, &h); err != nil {
		t.Fatal(err)
	}
	if i != nil {
		instance, pid, hb = *i, int(*p), *h
	}
	return
}

func TestNodeIDOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "n.db")
	s := open(t, path)
	id, err := s.NodeID(ctx)
	if err != nil || id == "" {
		t.Fatalf("NodeID = %q, %v", id, err)
	}
	var created string
	s.db.QueryRow(`SELECT created_at FROM node`).Scan(&created)
	s2 := open(t, path) // a second Store on the same file races ensureNode
	if id2, _ := s2.NodeID(ctx); id2 != id {
		t.Fatalf("second open node_id %q, want %q", id2, id)
	}
	var created2 string
	s2.db.QueryRow(`SELECT created_at FROM node`).Scan(&created2)
	if created2 != created || created == "" {
		t.Fatalf("created_at %q then %q", created, created2)
	}
}

func TestNodeIDNotInEvents(t *testing.T) {
	s := open(t, ":memory:")
	id, _ := s.NodeID(ctx)
	if err := s.AcquireLease(ctx, "inst", 7); err != nil {
		t.Fatal(err)
	}
	var n int
	s.db.QueryRow(`SELECT count(*) FROM events WHERE payload LIKE '%'||?||'%' OR type LIKE '%node_id%'`, id).Scan(&n)
	if h, _ := s.Head(ctx); h != 0 || n != 0 {
		t.Fatalf("head %d, %d rows mention the node_id", h, n)
	}
}

func TestAcquireLease(t *testing.T) {
	s := open(t, ":memory:")
	now := fakeClock(s)
	if err := s.AcquireLease(ctx, "a", 11); err != nil {
		t.Fatalf("empty lease: %v", err)
	}
	*now = now.Add(10*time.Second + 400*time.Millisecond) // 4.6s remain -> rounds up to 5
	err := s.AcquireLease(ctx, "b", 12)
	var held *LeaseHeldError
	if !errors.Is(err, ErrLeaseHeld) || !errors.As(err, &held) {
		t.Fatalf("err = %v, want LeaseHeldError", err)
	}
	if held.PID != 11 || held.Wait != 5*time.Second || !strings.Contains(err.Error(), "5s") {
		t.Fatalf("held = %+v (%v)", held, err)
	}
	*now = now.Add(4*time.Second + 600*time.Millisecond) // heartbeat_at == now-TTL: still held
	if err := s.AcquireLease(ctx, "b", 12); !errors.As(err, &held) || held.Wait != time.Second {
		t.Fatalf("at the TTL boundary: %v, want held with the 1s minimum wait", err)
	}
	*now = now.Add(time.Millisecond)
	id, _ := s.NodeID(ctx)
	if err := s.AcquireLease(ctx, "b", 12); err != nil {
		t.Fatalf("stale takeover: %v", err)
	}
	if i, p, _ := lease(t, s); i != "b" || p != 12 {
		t.Fatalf("lease = %q %d", i, p)
	}
	if id2, _ := s.NodeID(ctx); id2 != id {
		t.Fatal("node_id changed on takeover")
	}
}

func TestAcquireLeaseRace(t *testing.T) {
	path := filepath.Join(t.TempDir(), "r.db")
	a, b := open(t, path), open(t, path)
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i, s := range []*Store{a, b} {
		wg.Add(1)
		go func() { defer wg.Done(); errs[i] = s.AcquireLease(ctx, "inst"+string(rune('a'+i)), i) }()
	}
	wg.Wait()
	wins := 0
	for _, e := range errs {
		if e == nil {
			wins++
		} else if !errors.Is(e, ErrLeaseHeld) {
			t.Fatalf("loser error: %v", e)
		}
	}
	if wins != 1 {
		t.Fatalf("%d winners, want 1", wins)
	}
}

func TestLeaseIsNotAnEvent(t *testing.T) {
	s := open(t, ":memory:")
	ch := s.Changed()
	s.AcquireLease(ctx, "a", 1)
	s.Heartbeat(ctx, "a")
	s.ReleaseLease(ctx, "a")
	select {
	case <-ch:
		t.Fatal("Changed fired")
	default:
	}
	if h, _ := s.Head(ctx); h != 0 {
		t.Fatalf("head %d", h)
	}
}

func TestHeartbeat(t *testing.T) {
	s := open(t, ":memory:")
	now := fakeClock(s)
	s.AcquireLease(ctx, "a", 1)
	_, _, hb0 := lease(t, s)
	*now = now.Add(5 * time.Second)
	if err := s.Heartbeat(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	if _, _, hb := lease(t, s); hb != hb0+5000 {
		t.Fatalf("heartbeat_at %d, want %d", hb, hb0+5000)
	}
	if err := s.Heartbeat(ctx, "other"); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("foreign instance: %v, want ErrLeaseLost", err)
	}
	// a live holder that keeps heartbeating past the TTL is never taken over
	for i := 0; i < 5; i++ {
		*now = now.Add(5 * time.Second)
		if err := s.Heartbeat(ctx, "a"); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.AcquireLease(ctx, "b", 2); !errors.Is(err, ErrLeaseHeld) {
		t.Fatalf("live holder: %v, want held", err)
	}
}

func TestReleaseLease(t *testing.T) {
	s := open(t, ":memory:")
	s.AcquireLease(ctx, "a", 1)
	if err := s.ReleaseLease(ctx, "b"); err != nil {
		t.Fatal(err)
	}
	if i, _, _ := lease(t, s); i != "a" {
		t.Fatal("another instance's release cleared the lease")
	}
	if err := s.ReleaseLease(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	var n int
	s.db.QueryRow(`SELECT count(*) FROM node WHERE instance_id IS NULL AND pid IS NULL AND started_at IS NULL AND heartbeat_at IS NULL`).Scan(&n)
	if n != 1 {
		t.Fatal("lease columns not cleared")
	}
	if err := s.ReleaseLease(ctx, "a"); err != nil { // rows==0 is not an error
		t.Fatal(err)
	}
	if err := s.AcquireLease(ctx, "c", 3); err != nil {
		t.Fatalf("acquire after release: %v", err)
	}
}
