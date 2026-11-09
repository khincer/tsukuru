package api

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
	"time"

	"tsukuru/node/internal/commands"
	"tsukuru/node/internal/events"
	"tsukuru/node/internal/provider"
	"tsukuru/node/internal/provider/fake"
)

// createRig is a Router rig ("a", the rig's fake, and "b") with one registered project.
func createRig(t *testing.T) (*rig, projectBody, *fake.Fake) {
	t.Helper()
	b := fake.New()
	b.SessionPrefix = "b-ses-"
	g := routerRig(t, provider.Member{Name: "b", P: b})
	g.f.SessionPrefix = "a-ses-"
	return g, g.addProject(mkdir(t, "repo")), b
}

func newSession(provider, prompt string) string {
	return `{"provider":` + jsonStr(provider) + `,"prompt":` + jsonStr(prompt) + `}`
}

// A session starts in the project's folder on the named provider: 202 with its id, and it is
// listed as a session of the project.
func TestCreateSession(t *testing.T) {
	g, p, b := createRig(t)
	rec := g.call("POST", "/projects/"+p.ID+"/sessions", newSession("b", "build it"))
	g.want(rec, 202, "CreateSessionResponse")
	var body struct {
		SessionID string `json:"session_id"`
	}
	decode(t, rec, &body)
	if body.SessionID != "b-ses-1" {
		t.Fatalf("session_id %q, want b-ses-1", body.SessionID)
	}
	if len(b.Calls) == 0 || b.Calls[0].Method != "CreateSession" || b.Calls[0].Text != "build it" || len(g.f.Calls) != 0 {
		t.Fatalf("calls a=%+v b=%+v", g.f.Calls, b.Calls)
	}
	ss := g.sessionsOf("/projects/" + p.ID + "/sessions")
	if len(ss.Sessions) != 1 || ss.Sessions[0].ID != body.SessionID {
		t.Fatalf("project sessions = %+v, want the new one", ss.Sessions)
	}
}

// The folder is always the registered project's path: the request has no way to name another.
func TestCreateSessionUsesProjectPath(t *testing.T) {
	g, p, b := createRig(t)
	g.wantErr(g.call("POST", "/projects/"+p.ID+"/sessions", `{"provider":"b","prompt":"x","path":"C:\\elsewhere"}`), 400, "bad_request")
	g.want(g.call("POST", "/projects/"+p.ID+"/sessions", newSession("b", "x")), 202, "CreateSessionResponse")
	if n := len(b.Calls); n == 0 || b.Calls[n-1].Dir != p.Path {
		t.Fatalf("created in %+v, want %q", b.Calls, p.Path)
	}
}

func TestCreateSessionUnknownProject(t *testing.T) {
	g, _, b := createRig(t)
	g.wantErr(g.call("POST", "/projects/prj-0000000000000000/sessions", newSession("b", "x")), 404, "unknown_project")
	if len(b.Calls) != 0 {
		t.Fatalf("calls = %+v, want none", b.Calls)
	}
}

func TestCreateSessionRejects(t *testing.T) {
	g, p, b := createRig(t)
	path := "/projects/" + p.ID + "/sessions"
	for name, body := range map[string]string{
		"blank prompt":  newSession("b", " \t\n "),
		"no prompt":     `{"provider":"b"}`,
		"no provider":   `{"prompt":"x"}`,
		"empty name":    newSession("", "x"),
		"unknown field": `{"provider":"b","prompt":"x","dir":"/"}`,
		"not json":      `nope`,
	} {
		if rec := g.call("POST", path, body); rec.Code != 400 {
			t.Errorf("%s: status %d, want 400 (%s)", name, rec.Code, rec.Body)
		} else {
			g.wantErr(rec, 400, "bad_request")
		}
	}
	g.wantErr(g.call("POST", path, newSession("b", "x"), "Idempotency-Key", "bad key"), 400, "bad_request")
	g.wantErr(g.call("PUT", path, newSession("b", "x")), 405, "method_not_allowed")
	if len(b.Calls) != 0 {
		t.Fatalf("calls = %+v, want none", b.Calls)
	}
}

// An unknown provider, one that is down and one that cannot start sessions are all 409 with
// the same fixed text.
func TestCreateSessionProviderUnavailable(t *testing.T) {
	b := fake.New()
	b.SetCapabilities(provider.Capabilities{Transcripts: true})
	g := routerRig(t, provider.Member{Name: "b", P: b})
	p := g.addProject(mkdir(t, "repo"))
	path := "/projects/" + p.ID + "/sessions"
	g2 := routerRig(t, provider.Member{Name: "c", P: unreachable{fake.New()}})
	p2 := g2.addProject(mkdir(t, "repo2"))
	for name, rec := range map[string]func() string{
		"unknown":       func() string { return g.call("POST", path, newSession("SENTINEL-nope", "x")).Body.String() },
		"no capability": func() string { return g.call("POST", path, newSession("b", "x")).Body.String() },
		"down": func() string {
			return g2.call("POST", "/projects/"+p2.ID+"/sessions", newSession("c", "x")).Body.String()
		},
	} {
		body := rec()
		if !strings.Contains(body, `"provider_unavailable"`) || !strings.Contains(body, `"provider cannot start a session now"`) || strings.Contains(body, "SENTINEL") {
			t.Errorf("%s: %s", name, body)
		}
	}
	g.wantErr(g.call("POST", path, newSession("b", "x")), 409, "provider_unavailable")
	if len(b.Calls) != 0 {
		t.Fatalf("calls = %+v, want none", b.Calls)
	}
}

// The same Idempotency-Key and body answer the first session again, marked replayed, without a
// second creation; another body under the key is 422.
func TestCreateSessionIdempotent(t *testing.T) {
	g, p, b := createRig(t)
	path := "/projects/" + p.ID + "/sessions"
	first := g.call("POST", path, newSession("b", "hi"), "Idempotency-Key", "K-1")
	g.want(first, 202, "CreateSessionResponse")
	again := g.call("POST", path, newSession("b", "hi"), "Idempotency-Key", "K-1")
	g.want(again, 202, "CreateSessionResponse")
	if again.Body.String() != first.Body.String() || again.Header().Get("Idempotency-Replayed") != "true" {
		t.Fatalf("replay %q (replayed %q), want %q", again.Body, again.Header().Get("Idempotency-Replayed"), first.Body)
	}
	g.wantErr(g.call("POST", path, newSession("b", "bye"), "Idempotency-Key", "K-1"), 422, "idempotency_key_reused")
	n := 0
	for _, c := range b.Calls {
		if c.Method == "CreateSession" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("creations = %d, want 1", n)
	}
}

// A provider failure is 502; neither the body nor the log names the prompt or the folder.
func TestCreateSessionEchoesNothing(t *testing.T) {
	var logs bytes.Buffer
	b := fake.New()
	b.CreateSessionErr = commands.ErrProvider // any error: the adapters' are fixed text
	st, err := events.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	r := provider.NewRouter([]provider.Member{{Name: "b", P: b}}, provider.RouterOptions{})
	if _, err := r.Connect(t.Context()); err != nil {
		t.Fatal(err)
	}
	svc := commands.New(st, r, func() time.Time { return time.Unix(0, 0) })
	c := cfg()
	c.Log = slog.New(slog.NewTextHandler(&logs, nil))
	g := &rig{t, New(c, svc, st, r), st, svc, b, r}
	dir := mkdir(t, "SECRET-DIR")
	p := g.addProject(dir)
	rec := g.call("POST", "/projects/"+p.ID+"/sessions", newSession("b", "SECRET-PROMPT"))
	g.wantErr(rec, 502, "provider_error")
	for where, s := range map[string]string{"body": rec.Body.String(), "log": logs.String()} {
		if strings.Contains(s, "SECRET") {
			t.Errorf("%s carries the prompt or the folder: %s", where, s)
		}
	}
}

func TestCreateSessionNeedsTheToken(t *testing.T) {
	g, p, b := createRig(t)
	for _, kv := range [][]string{{"Authorization", ""}, {"Authorization", "Bearer wrong"}} {
		g.wantErr(g.call("POST", "/projects/"+p.ID+"/sessions", newSession("b", "x"), kv...), 401, "unauthorized")
	}
	if len(b.Calls) != 0 {
		t.Fatalf("calls = %+v, want none", b.Calls)
	}
}
