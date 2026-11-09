package commands

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"tsukuru/node/internal/events"
	"tsukuru/node/internal/provider"
	"tsukuru/node/internal/provider/fake"
)

// creating is a Service over a connected Router whose members are two fakes, "a" and "b",
// that can start sessions.
func creating(t *testing.T) (*Service, *events.Store, *fake.Fake, *fake.Fake) {
	t.Helper()
	a, b := fake.New(), fake.New()
	a.SessionPrefix, b.SessionPrefix = "a-ses-", "b-ses-"
	r := provider.NewRouter([]provider.Member{{Name: "a", P: a}, {Name: "b", P: b}}, provider.RouterOptions{})
	c, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	ch, err := r.Connect(c)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for range ch {
		}
	}()
	svc, st := newService(t, r)
	return svc, st, a, b
}

func creates(f *fake.Fake) int {
	n := 0
	for _, c := range f.Calls {
		if c.Method == "CreateSession" {
			n++
		}
	}
	return n
}

// The first prompt of a created session is a node.prompt row of the new session, under an op-
// id, owned by the member that created it and naming the Tsukuru project it was created in.
func TestCreateSessionKeyedRecordsPrompt(t *testing.T) {
	svc, st, a, b := creating(t)
	id, replayed, err := svc.CreateSessionKeyed(ctx, "K1", "b", "prj-1", "/work", "build it")
	if err != nil || replayed || id != "b-ses-1" {
		t.Fatalf("CreateSessionKeyed = %q, %v, %v; want b-ses-1", id, replayed, err)
	}
	if creates(a) != 0 || creates(b) != 1 || b.Calls[0].Dir != "/work" || b.Calls[0].Text != "build it" {
		t.Fatalf("calls a=%+v b=%+v", a.Calls, b.Calls)
	}
	rows := rowsOf(t, st, "node.prompt")
	if len(rows) != 1 {
		t.Fatalf("node.prompt rows = %d, want 1", len(rows))
	}
	e := rows[0]
	var p map[string]string
	if err := json.Unmarshal(e.Payload, &p); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"session_id": id, "text": "build it", "project": "prj-1", "idempotency_key": "K1"}
	if len(p) != len(want) || e.SessionID != id || e.Provider != "b" || !opIDRe.MatchString(e.CorrelationID) {
		t.Fatalf("row = %+v payload %v, want %v owned by b", e, p, want)
	}
	for k, v := range want {
		if p[k] != v {
			t.Fatalf("payload[%s] = %q, want %q", k, p[k], v)
		}
	}
}

// The same key with the same provider, project and prompt replays: the first id, no second
// creation, nothing written.
func TestCreateSessionKeyedReplay(t *testing.T) {
	svc, st, _, b := creating(t)
	id, _, err := svc.CreateSessionKeyed(ctx, "K1", "b", "prj-1", "/work", "hi")
	if err != nil {
		t.Fatal(err)
	}
	n := len(types(t, st))
	id2, replayed, err := svc.CreateSessionKeyed(ctx, "K1", "b", "prj-1", "/work", "hi")
	if err != nil || !replayed || id2 != id {
		t.Fatalf("replay = %q, %v, %v; want %q replayed", id2, replayed, err, id)
	}
	if creates(b) != 1 || len(types(t, st)) != n {
		t.Fatalf("creates = %d, rows %d -> %d; want one creation and nothing written", creates(b), n, len(types(t, st)))
	}
}

// A key stored by another request is a conflict: another prompt, project or provider, a key a
// prompt stored, and a creation key reused on a prompt of the new session.
func TestCreateSessionKeyedConflict(t *testing.T) {
	svc, _, _, b := creating(t)
	id, _, err := svc.CreateSessionKeyed(ctx, "KC", "b", "prj-1", "/work", "hi")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.PromptKeyed(ctx, "KP", id, "hi"); err != nil {
		t.Fatal(err)
	}
	for name, call := range map[string]func() error{
		"other prompt":   func() error { _, _, err := svc.CreateSessionKeyed(ctx, "KC", "b", "prj-1", "/work", "bye"); return err },
		"other project":  func() error { _, _, err := svc.CreateSessionKeyed(ctx, "KC", "b", "prj-2", "/work", "hi"); return err },
		"other provider": func() error { _, _, err := svc.CreateSessionKeyed(ctx, "KC", "a", "prj-1", "/work", "hi"); return err },
		"prompt key":     func() error { _, _, err := svc.CreateSessionKeyed(ctx, "KP", "b", "prj-1", "/work", "hi"); return err },
		"create key on prompt": func() error {
			_, _, err := svc.PromptKeyed(ctx, "KC", id, "hi")
			return err
		},
	} {
		if err := call(); !errors.Is(err, ErrIdempotencyConflict) {
			t.Errorf("%s: %v, want ErrIdempotencyConflict", name, err)
		}
	}
	if creates(b) != 1 {
		t.Fatalf("creates = %d, want 1", creates(b))
	}
}

// A creation that yields no session writes nothing and leaves the key free: a retry with it
// creates.
func TestCreateSessionFailureConsumesNoKey(t *testing.T) {
	svc, st, _, b := creating(t)
	b.CreateSessionErr = errors.New("opencode: creating the session failed")
	if id, _, err := svc.CreateSessionKeyed(ctx, "K1", "b", "prj-1", "/work", "hi"); id != "" || !errors.Is(err, ErrProvider) {
		t.Fatalf("CreateSessionKeyed = %q, %v; want ErrProvider and no id", id, err)
	}
	if got := types(t, st); len(got) != 0 {
		t.Fatalf("rows = %v, want none", got)
	}
	b.CreateSessionErr = nil
	if id, replayed, err := svc.CreateSessionKeyed(ctx, "K1", "b", "prj-1", "/work", "hi"); err != nil || replayed || id == "" {
		t.Fatalf("retry = %q, %v, %v; want a fresh creation", id, replayed, err)
	}
}

// A session that exists although its prompt failed is recorded (node.prompt, then node.error
// citing it) and returned with ErrProvider; its replay reports the failure again with the id.
func TestCreateSessionPartialFailure(t *testing.T) {
	svc, st, _, b := creating(t)
	b.OnPrompt = func(fake.Call) ([]provider.Event, error) { return nil, errors.New("opencode: the first prompt failed") }
	id, _, err := svc.CreateSessionKeyed(ctx, "K1", "b", "prj-1", "/work", "hi")
	if id != "b-ses-1" || !errors.Is(err, ErrProvider) {
		t.Fatalf("CreateSessionKeyed = %q, %v; want the id and ErrProvider", id, err)
	}
	if got := types(t, st); len(got) != 2 || got[0] != "node.prompt" || got[1] != "node.error" {
		t.Fatalf("rows = %v, want node.prompt then node.error", got)
	}
	id2, replayed, err := svc.CreateSessionKeyed(ctx, "K1", "b", "prj-1", "/work", "hi")
	if id2 != id || !replayed || !errors.Is(err, ErrProvider) {
		t.Fatalf("replay = %q, %v, %v; want the id, replayed, ErrProvider", id2, replayed, err)
	}
}

// A provider that cannot start a session now is ErrNoProvider, and nothing is written or called.
func TestCreateSessionNoProvider(t *testing.T) {
	svc, st, a, b := creating(t)
	b.SetCapabilities(provider.Capabilities{})
	for _, name := range []string{"b", "nope", ""} {
		if _, _, err := svc.CreateSessionKeyed(ctx, "", name, "prj-1", "/work", "hi"); !errors.Is(err, ErrNoProvider) {
			t.Errorf("%q: %v, want ErrNoProvider", name, err)
		}
	}
	plain, st2 := newService(t, fake.New()) // not a Router: no member can be named
	if _, _, err := plain.CreateSessionKeyed(ctx, "", "fake", "prj-1", "/work", "hi"); !errors.Is(err, ErrNoProvider) {
		t.Errorf("plain provider: %v, want ErrNoProvider", err)
	}
	if len(types(t, st))+len(types(t, st2)) != 0 || creates(a)+creates(b) != 0 {
		t.Fatalf("something was written or created")
	}
}
