package opencode

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tsukuru/node/internal/provider"
	"tsukuru/node/internal/provider/opencode/ocstub"
)

// started is a session.execution.started frame for sid: a resync trigger.
func started(sid string) string {
	return ocstub.Frame("session.execution.started", map[string]string{"sessionID": sid})
}

// succeeded is a session.execution.succeeded frame for sid: a resync trigger that decodes to
// no event.
func succeeded(sid string) string {
	return ocstub.Frame("session.execution.succeeded", map[string]string{"sessionID": sid})
}

// connectedV2 starts a v2 stub and an adapter on it. Connect's version gate refuses 2.x
// until the probe lands, so the test enters through start with the v2 backend selected.
func connectedV2(t *testing.T, tune func(*Adapter)) (*ocstub.V2, <-chan provider.Event) {
	t.Helper()
	stub := ocstub.NewV2("")
	return stub, connectV2(t, stub, tune)
}

// connectV2 attaches an adapter to stub, which the test may have seeded first.
func connectV2(t *testing.T, stub *ocstub.V2, tune func(*Adapter)) <-chan provider.Event {
	t.Helper()
	t.Cleanup(stub.Close)
	cfg := NewConfig(stub.URL(), "")
	fast(&cfg)
	a, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	a.be = v2{a.c}
	a.runs = true
	tune(a)
	ctx, cancel := context.WithCancel(bg)
	t.Cleanup(cancel)
	ch, err := a.start(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return ch
}

func hits(stub *ocstub.V2, req string) int {
	n := 0
	for _, r := range stub.Requests() {
		if r == req {
			n++
		}
	}
	return n
}

const (
	resyncReq      = "GET /api/session/active" // one per resync: the status read
	sessionListReq = "GET /api/session"
	subscribeReq   = "GET /api/event"
)

// settle gives a wrongly extra resync time to show up; it can only hide a failure, never
// invent one.
func settle() { time.Sleep(150 * time.Millisecond) }

// comments writes SSE comments every 30ms for d.
func comments(stub *ocstub.V2, d time.Duration) {
	for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(30 * time.Millisecond) {
		stub.Comment()
	}
}

func TestV2TriggerSetDecode(t *testing.T) {
	var b backend = v2{newClient("http://127.0.0.1:1", "")}
	for _, tc := range []struct {
		typ    string
		resync bool
	}{
		{"permission.asked", true},
		{"permission.replied", true},
		{"session.execution.succeeded", true},
		{"session.execution.interrupted", true},
		{"session.execution.failed", true},
		{"session.text.delta", false},
		{"session.step.started", false},
		{"session.tool.called", false},
		{"session.executions", false},
		{"server.connected", false},
		{"project.updated", false},
	} {
		frame := `{"id":"evt_1","created":5,"type":"` + tc.typ + `","data":{"sessionID":"ses_1","id":"x"}}`
		typ, props, sid, resync := b.decode(frame)
		if typ != tc.typ || string(props) != `{"sessionID":"ses_1","id":"x"}` || sid != "ses_1" || resync != tc.resync {
			t.Errorf("%s: decode = %q %s %q %v", tc.typ, typ, props, sid, resync)
		}
	}
	if typ, _, _, resync := b.decode("not json"); typ != "" || resync {
		t.Errorf("garbage decoded as %q %v", typ, resync)
	}
	if _, _, sid, _ := b.decode(`{"type":"server.connected","data":{}}`); sid != "" {
		t.Errorf("sid = %q for a frame without one", sid)
	}
}

// A trigger and a heartbeat comment can arrive in one read; the comment keeps the buffer
// non-empty and used to starve the resync while resetting the watchdog (design C2).
func TestV2TriggerPlusCommentOneWrite(t *testing.T) {
	stub, _ := connectedV2(t, func(a *Adapter) { a.idle = 300 * time.Millisecond })
	stub.Emit(started("ses_1") + ":\n\n")
	comments(stub, 900*time.Millisecond) // three idle periods of comments only
	if got := hits(stub, resyncReq); got != 2 {
		t.Fatalf("resyncs = %d (attach + one), want 2", got)
	}
	if got := hits(stub, subscribeReq); got != 1 {
		t.Fatalf("subscriptions = %d, want 1: comments are liveness", got)
	}
}

func TestV2ContinuousDeltasResyncWithinCoalesceMax(t *testing.T) {
	var clock atomic.Int64
	stub, ch := connectedV2(t, func(a *Adapter) {
		a.now = func() time.Time { return time.Unix(0, 0).Add(time.Duration(clock.Add(1)) * 100 * time.Millisecond) }
	})
	stub.Ask("s1", "p1") // appears only through a resync
	delta := ocstub.Frame("session.text.delta", map[string]string{"sessionID": "s1"})
	stub.Emit(succeeded("s1") + delta + delta + delta + delta +
		ocstub.Frame("permission.asked", map[string]string{"id": "p2", "sessionID": "s1"}))
	// 100ms per clock read: the bound (250ms) is reached on the third frame, long before the
	// buffered burst runs dry, so the resync's p1 comes before the live p2.
	if ev := recv(t, ch); ev.PermissionID != "p1" || !synthetic(ev) {
		t.Fatalf("first event %+v (%s), want the synthetic p1 from a resync inside the burst", ev, ev.Raw)
	}
}

func TestV2BurstOneWriteOneResync(t *testing.T) {
	stub, _ := connectedV2(t, func(*Adapter) {})
	stub.Emit(started("a") + started("b") + started("c") + started("d") + started("e"))
	waitFor(t, "the burst resync", func() bool { return hits(stub, resyncReq) >= 2 })
	settle()
	if got := hits(stub, resyncReq); got != 2 {
		t.Fatalf("resyncs = %d, want attach + 1", got)
	}
}

func TestV2UnrelatedFramesNoResync(t *testing.T) {
	stub, _ := connectedV2(t, func(*Adapter) {})
	for _, typ := range []string{"session.text.delta", "session.step.started", "server.connected", "project.updated"} {
		stub.Emit(ocstub.Frame(typ, map[string]string{"sessionID": "s1"}))
	}
	settle()
	if got := hits(stub, resyncReq); got != 1 {
		t.Fatalf("resyncs = %d, want only the attach", got)
	}
}

func TestV2CommentsOnlyNoReconnect(t *testing.T) {
	stub, _ := connectedV2(t, func(a *Adapter) { a.idle = 300 * time.Millisecond })
	comments(stub, 900*time.Millisecond)
	if got := hits(stub, subscribeReq); got != 1 {
		t.Fatalf("subscriptions = %d, want 1", got)
	}
	if got := hits(stub, resyncReq); got != 1 {
		t.Fatalf("resyncs = %d, want only the attach", got)
	}
}

func TestV2SilentStreamReconnects(t *testing.T) {
	stub, _ := connectedV2(t, func(a *Adapter) { a.idle = 100 * time.Millisecond })
	waitFor(t, "a second subscription", func() bool { return hits(stub, subscribeReq) >= 2 })
}

// A resync stops the watchdog; it must be armed again afterwards or a stream that goes
// silent after a trigger is never noticed.
func TestWatchdogResetAfterResync(t *testing.T) {
	stub, _ := connectedV2(t, func(a *Adapter) { a.idle = 400 * time.Millisecond })
	stub.Emit(started("ses_1"))
	waitFor(t, "the resync", func() bool { return hits(stub, resyncReq) >= 2 })
	waitFor(t, "a reconnect after the silence that follows it", func() bool { return hits(stub, subscribeReq) >= 2 })
}

func TestV2ResyncErrorReconnects(t *testing.T) {
	stub, _ := connectedV2(t, func(*Adapter) {})
	stub.FailActive(500)
	stub.Emit(started("ses_1"))
	waitFor(t, "a reconnect", func() bool { return hits(stub, subscribeReq) >= 2 })
}

// The v1 attach reads the same requests as before the seam; compared as a set so a later
// reorder of the reads does not matter.
func TestV1ResyncRequestSetUnchanged(t *testing.T) {
	stub := ocstub.New("")
	t.Cleanup(stub.Close)
	stub.Ask("s1", "p1")
	target, _ := url.Parse(stub.URL())
	proxy := httputil.NewSingleHostReverseProxy(target)
	var mu sync.Mutex
	var seen []string
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		if req := r.Method + " " + r.URL.Path; !slices.Contains(seen, req) {
			seen = append(seen, req)
		}
		mu.Unlock()
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(front.Close)
	a, err := New(NewConfig(front.URL, ""))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(bg)
	t.Cleanup(cancel)
	if _, err := a.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	slices.Sort(seen)
	want := []string{"GET /event", "GET /global/health", "GET /permission", "GET /session", "GET /session/status"}
	if !slices.Equal(seen, want) {
		t.Fatalf("requests %v, want %v", seen, want)
	}
}
