package opencode

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"

	"tsukuru/node/internal/provider"
	"tsukuru/node/internal/provider/opencode/ocstub"
)

// v2Adapter is an adapter on a v2 stub that has not attached: tests drive resync directly.
func v2Adapter(t *testing.T, stub *ocstub.V2, wrap func(backend) backend) *Adapter {
	t.Helper()
	t.Cleanup(stub.Close)
	a, err := New(NewConfig(stub.URL(), ""))
	if err != nil {
		t.Fatal(err)
	}
	a.be = v2{a.c}
	if wrap != nil {
		a.be = wrap(a.be)
	}
	return a
}

// spyBackend records the sids every permissions call receives and stands in for the actions
// that are still v2 stubs (interrupt, reply).
type spyBackend struct {
	backend
	mu      sync.Mutex
	sids    [][]string
	replied []string
}

func (s *spyBackend) permissions(ctx context.Context, sids []string) ([]perm, error) {
	s.mu.Lock()
	s.sids = append(s.sids, sids)
	s.mu.Unlock()
	return s.backend.permissions(ctx, sids)
}

func (s *spyBackend) interrupt(context.Context, string) error { return nil }

func (s *spyBackend) reply(_ context.Context, sid, pid string, _ provider.Reply) error {
	s.mu.Lock()
	s.replied = append(s.replied, sid+"/"+pid)
	s.mu.Unlock()
	return nil
}

func spied(spy **spyBackend) func(backend) backend {
	return func(b backend) backend { *spy = &spyBackend{backend: b}; return *spy }
}

// The candidate sessions are the active ones plus every tracked pending permission's, sorted.
func TestV2PermissionsPendingSidIncluded(t *testing.T) {
	stub := ocstub.NewV2("")
	stub.Ask("s_b", "p_b")
	stub.AddSession("s_pending")
	var spy *spyBackend
	a := v2Adapter(t, stub, spied(&spy))
	tr := newTracker()
	tr.pending["p_old"] = "s_pending"
	evs, err := a.resync(bg, tr, false)
	if err != nil {
		t.Fatal(err)
	}
	if want := [][]string{{"s_b", "s_pending"}}; !reflect.DeepEqual(spy.sids, want) {
		t.Fatalf("candidates %v, want %v", spy.sids, want)
	}
	var replied bool
	for _, ev := range evs {
		replied = replied || (ev.Type == provider.PermissionReplied && ev.PermissionID == "p_old")
	}
	if !replied {
		t.Fatalf("events %+v: the pending permission that left the list is replied", evs)
	}
}

// The candidate slice is non-nil even when empty: v2 reads nil as "ask every active session".
func TestV2ResyncNonNilCandidates(t *testing.T) {
	stub := ocstub.NewV2("")
	var spy *spyBackend
	a := v2Adapter(t, stub, spied(&spy))
	if _, err := a.resync(bg, newTracker(), false); err != nil {
		t.Fatal(err)
	}
	if len(spy.sids) != 1 || spy.sids[0] == nil || len(spy.sids[0]) != 0 {
		t.Fatalf("candidates %#v, want one non-nil empty slice", spy.sids)
	}
	if got := stub.Requests(); len(got) != 1 || got[0] != resyncReq {
		t.Fatalf("requests %v: with nothing active only the status is read", got)
	}
}

// An active session that answers 404 SessionNotFoundError fails the resync: the tracker is
// untouched and no replied is invented (design gate 1).
func TestV2ResyncActiveSid404Fails(t *testing.T) {
	stub := ocstub.NewV2("")
	stub.Activate("ghost")
	a := v2Adapter(t, stub, nil)
	tr := newTracker()
	tr.pending["p1"] = "ghost"
	evs, err := a.resync(bg, tr, true)
	if err == nil || len(evs) != 0 {
		t.Fatalf("resync = %+v %v, want an error and no events", evs, err)
	}
	if len(tr.pending) != 1 || tr.pending["p1"] != "ghost" || len(tr.busy) != 0 {
		t.Fatalf("tracker changed: pending %v busy %v", tr.pending, tr.busy)
	}
}

// Any other failed per-session read (here a 404 LocationNotFoundError) fails the resync too.
func TestV2ResyncLocationNotFoundFails(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/session/active" {
			w.Write([]byte(`{"data":{"s1":{"type":"running"}}}`))
			return
		}
		w.WriteHeader(404)
		w.Write([]byte(`{"_tag":"LocationNotFoundError","location":{"directory":"/x"},"message":"m"}`))
	}))
	defer srv.Close()
	a, err := New(NewConfig(srv.URL, ""))
	if err != nil {
		t.Fatal(err)
	}
	a.be = v2{a.c}
	tr := newTracker()
	tr.pending["p1"] = "s1"
	if evs, err := a.resync(bg, tr, true); err == nil || len(evs) != 0 || tr.pending["p1"] != "s1" || len(tr.busy) != 0 {
		t.Fatalf("resync = %+v %v, tracker pending %v busy %v", evs, err, tr.pending, tr.busy)
	}
}

// OpenCode removes the pending permissions of an interrupted session without a
// permission.replied; the resync the interrupt event triggers synthesizes it, and no reply
// is ever sent (design C7).
func TestV2InterruptAutoRemovalReplied(t *testing.T) {
	stub := ocstub.NewV2("")
	stub.Ask("s1", "p1")
	ch := connectV2(t, stub, func(*Adapter) {})
	if ev := recv(t, ch); ev.Type != provider.PermissionAsked || ev.PermissionID != "p1" || !synthetic(ev) {
		t.Fatalf("attach event %+v, want the synthetic asked p1", ev)
	}
	if ev := recv(t, ch); ev.Type != provider.SessionStatus || ev.SessionID != "s1" {
		t.Fatalf("attach event %+v, want s1 busy", ev)
	}
	stub.Interrupt("s1")
	var types []string
	for i := 0; i < 3; i++ {
		ev := recv(t, ch)
		types = append(types, ev.Type)
		if i == 0 && (ev.Type != provider.PermissionReplied || ev.PermissionID != "p1" || ev.SessionID != "s1" || !synthetic(ev)) {
			t.Fatalf("first event after the interrupt %+v (%s), want the synthetic replied p1", ev, ev.Raw)
		}
	}
	if want := []string{provider.PermissionReplied, provider.SessionError, provider.SessionStatus}; !reflect.DeepEqual(types, want) {
		t.Fatalf("events %v, want %v: the interrupted outcome follows the replied", types, want)
	}
	for _, r := range stub.Requests() {
		if strings.Contains(r, "/reply") {
			t.Errorf("request %q: the auto-removal must not reach a reply route", r)
		}
	}
}

// Abort lists the permissions of the session it aborted, not of every active one.
func TestV2AbortAsksOnlySidRoute(t *testing.T) {
	stub := ocstub.NewV2("")
	stub.Ask("s1", "p1")
	stub.Ask("s2", "p2")
	var spy *spyBackend
	a := v2Adapter(t, stub, spied(&spy))
	if err := a.Abort(bg, "s1"); err != nil {
		t.Fatal(err)
	}
	if want := []string{"GET /api/session/s1/permission"}; !reflect.DeepEqual(stub.Requests(), want) {
		t.Fatalf("requests %v, want %v", stub.Requests(), want)
	}
	if want := []string{"s1/p1"}; !reflect.DeepEqual(spy.replied, want) {
		t.Fatalf("rejected %v, want %v", spy.replied, want)
	}
}

// Recovery asks for every pending permission of every active session: nil sids.
func TestV2UnresolvedPermissionsNilSids(t *testing.T) {
	stub := ocstub.NewV2("")
	stub.Ask("s1", "p1")
	stub.Ask("s2", "p2")
	var spy *spyBackend
	a := v2Adapter(t, stub, spied(&spy))
	ids, err := a.UnresolvedPermissions(bg)
	if want := []string{"p1", "p2"}; err != nil || !reflect.DeepEqual(ids, want) {
		t.Fatalf("ids %v %v, want %v", ids, err, want)
	}
	if len(spy.sids) != 1 || spy.sids[0] != nil {
		t.Fatalf("sids %#v, want one nil", spy.sids)
	}
}

// The session list is read when the stream attaches, not for every burst (design C4).
func TestV2AttachOneSessionList(t *testing.T) {
	stub, _ := connectedV2(t, func(*Adapter) {})
	if got := hits(stub, sessionListReq); got != 1 {
		t.Fatalf("session lists after attach = %d, want 1", got)
	}
}

func TestV2BurstNoSessionList(t *testing.T) {
	stub, _ := connectedV2(t, func(*Adapter) {})
	stub.Emit(succeeded("a") + succeeded("b"))
	waitFor(t, "the burst resync", func() bool { return hits(stub, resyncReq) >= 2 })
	settle()
	if got := hits(stub, sessionListReq); got != 1 {
		t.Fatalf("session lists = %d, want only the attach's", got)
	}
}

// A burst resync does not list sessions, yet the events it synthesizes for a session the
// cache does not know are stamped with its project (one lookup on the miss).
func TestV2BurstResyncStampsProject(t *testing.T) {
	stub, ch := connectedV2(t, func(*Adapter) {})
	stub.Ask("s1", "p1")
	stub.Emit(succeeded("s1"))
	ev := recv(t, ch)
	if ev.Type != provider.PermissionAsked || ev.PermissionID != "p1" || ev.ProjectID != "prj_stub" {
		t.Fatalf("event %+v, want the asked p1 stamped prj_stub", ev)
	}
	settle()
	if got := hits(stub, sessionListReq); got != 2 {
		t.Fatalf("session lists = %d, want the attach's plus one for the cache miss", got)
	}
}
