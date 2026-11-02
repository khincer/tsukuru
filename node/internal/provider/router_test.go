package provider_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"tsukuru/node/internal/provider"
	"tsukuru/node/internal/provider/fake"
)

// newRouter builds a Router over two fakes, a and b, logging into the returned buffer.
func newRouter(t *testing.T) (*provider.Router, *fake.Fake, *fake.Fake, *bytes.Buffer) {
	t.Helper()
	a, b := fake.New(), fake.New()
	var log bytes.Buffer
	r := provider.NewRouter([]provider.Member{{Name: "a", P: a}, {Name: "b", P: b}},
		provider.RouterOptions{Log: slog.New(slog.NewTextHandler(&log, nil))})
	return r, a, b, &log
}

func list(t *testing.T, r *provider.Router) []provider.Session {
	t.Helper()
	ss, err := r.Sessions(context.Background())
	if err != nil {
		t.Fatalf("Sessions: %v", err)
	}
	return ss
}

func methods(f *fake.Fake) []string {
	var out []string
	for _, c := range f.Calls {
		out = append(out, c.Method+":"+c.SessionID)
	}
	return out
}

func TestRouterRoutesPromptToOwner(t *testing.T) {
	r, a, b, _ := newRouter(t)
	b.AddSession(provider.Session{ID: "s1"})
	list(t, r)
	if err := r.SendPrompt(context.Background(), "s1", "hi"); err != nil {
		t.Fatal(err)
	}
	if got := methods(b); !slices.Equal(got, []string{"SendPrompt:s1"}) {
		t.Fatalf("b calls = %v", got)
	}
	if len(a.Calls) != 0 {
		t.Fatalf("a calls = %v, want none", methods(a))
	}
	if o, ok := r.Owner("s1"); !ok || o != "b" {
		t.Fatalf("Owner = %q, %v; want b", o, ok)
	}
}

func TestRouterRoutesEveryCallToOwner(t *testing.T) {
	r, a, b, _ := newRouter(t)
	a.AddSession(provider.Session{ID: "s1"})
	b.Ask("s2", "p1")
	b.SetMessages("s2", []provider.Message{{ID: "m1", Role: "user"}})
	list(t, r)
	ctx := context.Background()
	if err := r.ReplyPermission(ctx, "s2", "p1", provider.Once); err != nil {
		t.Fatal(err)
	}
	if err := r.Abort(ctx, "s2"); err != nil {
		t.Fatal(err)
	}
	ms, err := r.Messages(ctx, "s2", 10)
	if err != nil || len(ms) != 1 {
		t.Fatalf("Messages = %v, %v", ms, err)
	}
	if _, err := r.Usage(ctx, "s2"); err != nil {
		t.Fatalf("Usage: %v", err)
	}
	if got := methods(b); !slices.Equal(got, []string{"ReplyPermission:s2", "Abort:s2"}) {
		t.Fatalf("b calls = %v", got)
	}
	if len(a.Calls) != 0 {
		t.Fatalf("a calls = %v, want none", methods(a))
	}
}

func TestRouterUnionListsWithProvider(t *testing.T) {
	r, a, b, _ := newRouter(t)
	a.AddSession(provider.Session{ID: "s1", Title: "one"})
	b.AddSession(provider.Session{ID: "s2", Title: "two"})
	got := list(t, r)
	want := []provider.Session{{ID: "s1", Title: "one", Provider: "a"}, {ID: "s2", Title: "two", Provider: "b"}}
	if !slices.Equal(got, want) {
		t.Fatalf("Sessions = %+v, want %+v", got, want)
	}
}

func TestRouterListingErrorSkipsMember(t *testing.T) {
	r, a, b, log := newRouter(t)
	a.SessionsErr = errors.New("down")
	a.AddSession(provider.Session{ID: "s1"})
	b.AddSession(provider.Session{ID: "s2"})
	got := list(t, r)
	if len(got) != 1 || got[0].ID != "s2" || got[0].Provider != "b" {
		t.Fatalf("Sessions = %+v, want only s2 from b", got)
	}
	// The member's error may carry a URL or path, so only a fixed line is logged.
	if !strings.Contains(log.String(), `msg="provider: listing sessions failed" provider=a`) || strings.Contains(log.String(), "down") {
		t.Fatalf("log = %q, want the fixed line without the member's error", log.String())
	}
}

func TestRouterListingFailsWhenEveryMemberFails(t *testing.T) {
	r, a, b, _ := newRouter(t)
	a.SessionsErr = errors.New("a down")
	b.SessionsErr = errors.New("b down")
	if _, err := r.Sessions(context.Background()); err == nil {
		t.Fatal("Sessions error = nil, want an error when no member answered")
	}
}

func TestUnknownSessionNotFound(t *testing.T) {
	r, _, _, _ := newRouter(t)
	ctx := context.Background()
	for name, err := range map[string]error{
		"SendPrompt":      r.SendPrompt(ctx, "nope", "hi"),
		"ReplyPermission": r.ReplyPermission(ctx, "nope", "p1", provider.Once),
		"Abort":           r.Abort(ctx, "nope"),
	} {
		if !errors.Is(err, provider.ErrSessionNotFound) {
			t.Errorf("%s err = %v, want ErrSessionNotFound", name, err)
		}
	}
	if _, err := r.Messages(ctx, "nope", 1); !errors.Is(err, provider.ErrSessionNotFound) {
		t.Errorf("Messages err = %v, want ErrSessionNotFound", err)
	}
	if _, err := r.Usage(ctx, "nope"); !errors.Is(err, provider.ErrSessionNotFound) {
		t.Errorf("Usage err = %v, want ErrSessionNotFound", err)
	}
}

func TestCollidingSessionIsRefused(t *testing.T) {
	r, a, b, log := newRouter(t)
	a.AddSession(provider.Session{ID: "s1"})
	b.AddSession(provider.Session{ID: "s1"})
	b.AddSession(provider.Session{ID: "s2"})
	got := list(t, r)
	if len(got) != 1 || got[0].ID != "s2" {
		t.Fatalf("Sessions = %+v, want only s2", got)
	}
	list(t, r) // a second listing must not log the collision again
	if err := r.SendPrompt(context.Background(), "s1", "hi"); !errors.Is(err, provider.ErrSessionCollision) {
		t.Fatalf("SendPrompt err = %v, want ErrSessionCollision", err)
	}
	if len(a.Calls)+len(b.Calls) != 0 {
		t.Fatalf("calls a=%v b=%v, want none", methods(a), methods(b))
	}
	if _, ok := r.Owner("s1"); ok {
		t.Fatal("Owner(s1) ok, want no owner for a colliding id")
	}
	if n := strings.Count(log.String(), provider.ErrSessionCollision.Error()); n != 1 {
		t.Fatalf("collision logged %d times, want 1:\n%s", n, log.String())
	}
}

func TestSeededOwnerRoutes(t *testing.T) {
	r, a, b, _ := newRouter(t)
	r.Seed(map[string]string{"s9": "b"})
	if err := r.ReplyPermission(context.Background(), "s9", "p1", provider.Once); err != nil {
		t.Fatal(err)
	}
	if got := methods(b); !slices.Equal(got, []string{"ReplyPermission:s9"}) {
		t.Fatalf("b calls = %v", got)
	}
	if len(a.Calls) != 0 {
		t.Fatalf("a calls = %v, want none", methods(a))
	}
}

func TestSeedDoesNotOverrideListing(t *testing.T) {
	for _, seedFirst := range []bool{true, false} {
		r, a, b, log := newRouter(t)
		a.AddSession(provider.Session{ID: "s1"})
		if seedFirst {
			r.Seed(map[string]string{"s1": "b"})
		}
		list(t, r)
		if !seedFirst {
			r.Seed(map[string]string{"s1": "b"})
		}
		if err := r.SendPrompt(context.Background(), "s1", "hi"); err != nil {
			t.Fatalf("seedFirst=%v: %v", seedFirst, err)
		}
		if got := methods(a); !slices.Equal(got, []string{"SendPrompt:s1"}) || len(b.Calls) != 0 {
			t.Fatalf("seedFirst=%v: a=%v b=%v, want the prompt at a only", seedFirst, got, methods(b))
		}
		if strings.Contains(log.String(), provider.ErrSessionCollision.Error()) {
			t.Fatalf("seedFirst=%v: a seed is not a collision:\n%s", seedFirst, log.String())
		}
	}
}

func TestSessionErrorsSplitByOwner(t *testing.T) {
	r, a, b, _ := newRouter(t)
	a.AddSession(provider.Session{ID: "s1"})
	b.AddSession(provider.Session{ID: "s2"})
	a.Emit(provider.Event{Type: provider.SessionError, SessionID: "s1", Raw: []byte(`{"error":{"name":"A"}}`)})
	b.Emit(provider.Event{Type: provider.SessionError, SessionID: "s2", Raw: []byte(`{"error":{"name":"B"}}`)})
	// b also holds an error for s1, which it does not own: it must not be asked about s1.
	b.Emit(provider.Event{Type: provider.SessionError, SessionID: "s1", Raw: []byte(`{"error":{"name":"WRONG"}}`)})
	list(t, r)
	got, err := r.SessionErrors(context.Background(), []string{"s1", "s2", "unknown"})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]json.RawMessage{"s1": []byte(`{"name":"A"}`), "s2": []byte(`{"name":"B"}`)}
	if len(got) != len(want) || string(got["s1"]) != string(want["s1"]) || string(got["s2"]) != string(want["s2"]) {
		t.Fatalf("SessionErrors = %s, want %s", fmtErrs(got), fmtErrs(want))
	}
}

func TestSessionErrorsFailsWhenAnOwnerFails(t *testing.T) {
	r, a, b, _ := newRouter(t)
	a.AddSession(provider.Session{ID: "s1"})
	b.AddSession(provider.Session{ID: "s2"})
	list(t, r)
	b.SessionErrorsErr = errors.New("b down")
	if _, err := r.SessionErrors(context.Background(), []string{"s1", "s2"}); err == nil {
		t.Fatal("err = nil, want b's failure: a missing id would read as no failure")
	}
}

func fmtErrs(m map[string]json.RawMessage) string {
	b, _ := json.Marshal(m)
	return string(b)
}

func TestRouterStatusMapAndUnresolvedAreUnions(t *testing.T) {
	r, a, b, log := newRouter(t)
	a.Ask("s1", "p1")
	b.Ask("s2", "p2")
	ctx := context.Background()
	st, err := r.SessionStatusMap(ctx)
	if err != nil || st["s1"] != "busy" || st["s2"] != "busy" || len(st) != 2 {
		t.Fatalf("SessionStatusMap = %v, %v", st, err)
	}
	ps, err := r.UnresolvedPermissions(ctx)
	if err != nil || !slices.Equal(ps, []string{"p1", "p2"}) {
		t.Fatalf("UnresolvedPermissions = %v, %v", ps, err)
	}
	a.SessionStatusMapErr = errors.New("a down")
	if st, err = r.SessionStatusMap(ctx); err != nil || len(st) != 1 || st["s2"] != "busy" {
		t.Fatalf("SessionStatusMap with a down = %v, %v; want only s2", st, err)
	}
	if !strings.Contains(log.String(), `msg="provider: session statuses failed" provider=a`) || strings.Contains(log.String(), "down") {
		t.Fatalf("log = %q, want the fixed line without the member's error", log.String())
	}
	a.UnresolvedPermissionsErr = errors.New("a down")
	if _, err = r.UnresolvedPermissions(ctx); err == nil {
		t.Fatal("UnresolvedPermissions err = nil, want a's failure: a missing id would read as resolved")
	}
}

func TestRouterCapabilitiesAreTheOr(t *testing.T) {
	r, a, b, _ := newRouter(t)
	a.SetCapabilities(provider.Capabilities{StartSession: true})
	b.SetCapabilities(provider.Capabilities{Usage: true, Transcripts: true})
	want := provider.Capabilities{StartSession: true, Usage: true, Transcripts: true}
	if got := r.Capabilities(); got != want {
		t.Fatalf("Capabilities = %+v, want %+v", got, want)
	}
}

func TestRouterMembersAndAvailable(t *testing.T) {
	r, _, b, _ := newRouter(t)
	if got := r.Available(); !slices.Equal(got, []string{"a", "b"}) {
		t.Fatalf("Available = %v", got)
	}
	if p, ok := r.Member("b"); !ok || p != provider.Provider(b) {
		t.Fatalf("Member(b) = %v, %v", p, ok)
	}
	if _, ok := r.Member("zz"); ok {
		t.Fatal("Member(zz) ok, want false")
	}
}
