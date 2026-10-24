package ocstub

import (
	"bufio"
	"encoding/json"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

func TestOcstubV2Auth(t *testing.T) {
	s := NewV2("pw")
	defer s.Close()
	code, body, h := doAt(t, s.srv.URL, "GET", "/global/health", "", "")
	if code != 200 || !strings.HasPrefix(h.Get("Content-Type"), "text/html") || !strings.Contains(body, "<html") {
		t.Fatalf("health: %d %q %v", code, body, h)
	}
	for _, path := range []string{"/api/info", "/api/session", "/api/session/active", "/api/permission/request"} {
		if code, _, h := doAt(t, s.srv.URL, "GET", path, "", ""); code != 401 || h.Get("WWW-Authenticate") == "" {
			t.Errorf("%s without credential: %d %v", path, code, h)
		}
		if code, _, _ := doAt(t, s.srv.URL, "GET", path, "", "wrong"); code != 401 {
			t.Errorf("%s wrong password: %d", path, code)
		}
		if code, _, _ := doAt(t, s.srv.URL, "GET", path, "", "pw"); code != 200 {
			t.Errorf("%s right password: %d", path, code)
		}
	}
	// Writes are protected too.
	if code, _, h := doAt(t, s.srv.URL, "POST", "/api/session", `{"permissions":[]}`, ""); code != 401 || h.Get("WWW-Authenticate") == "" {
		t.Errorf("POST /api/session without credential: %d %v", code, h)
	}
	if code, _, _ := doAt(t, s.srv.URL, "POST", "/api/session", `{"permissions":[]}`, "pw"); code != 200 {
		t.Errorf("POST /api/session right password: %d", code)
	}
	open := NewV2("")
	defer open.Close()
	if code, _, _ := doAt(t, open.srv.URL, "GET", "/api/info", "", ""); code != 200 {
		t.Fatalf("NewV2(\"\") must disable auth, got %d", code)
	}
}

// Every body the v2 stub serves must validate against the vendored 2.0.29 schema, so the
// stub cannot drift from the server the adapter targets.
func TestOcstubV2SchemaConformance(t *testing.T) {
	raw, err := os.ReadFile("../testdata/opencode-2.0.29-subset.json")
	if err != nil {
		t.Fatal(err)
	}
	doc, err := jsonschema.UnmarshalJSON(strings.NewReader(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	c := jsonschema.NewCompiler()
	if err := c.AddResource("mem://subset.json", doc); err != nil {
		t.Fatal(err)
	}
	check := func(name string, body string) {
		t.Helper()
		sch, err := c.Compile("mem://subset.json#/components/schemas/" + name)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		v, err := jsonschema.UnmarshalJSON(strings.NewReader(body))
		if err != nil {
			t.Fatalf("%s: body %q: %v", name, body, err)
		}
		if err := sch.Validate(v); err != nil {
			t.Errorf("%s: %v\nbody: %s", name, err, body)
		}
	}

	s := NewV2("")
	defer s.Close()
	s.AddSession("ses_1")
	s.Ask("ses_1", "per_1")

	get := func(path string) string {
		t.Helper()
		code, body, _ := doAt(t, s.srv.URL, "GET", path, "", "")
		if code != 200 {
			t.Fatalf("GET %s: %d %s", path, code, body)
		}
		return body
	}
	post := func(path, body string) (int, string) {
		t.Helper()
		code, out, _ := doAt(t, s.srv.URL, "POST", path, body, "")
		return code, out
	}
	check("resp.info", get("/api/info"))
	check("resp.sessions", get("/api/session"))
	check("resp.active", get("/api/session/active"))
	check("resp.permissions", get("/api/permission/request"))
	check("resp.messages", get("/api/session/ses_1/message?limit=5&order=desc"))

	// Request bodies the adapter will send are valid, and the stub accepts them.
	reqCreate := `{"permissions":[{"action":"bash","resource":"*","effect":"allow"}]}`
	check("req.createSession", reqCreate)
	code, out := post("/api/session", reqCreate)
	if code != 200 {
		t.Fatalf("POST /api/session: %d %s", code, out)
	}
	check("resp.createSession", out)
	var created struct{ Data struct{ ID string } }
	if err := json.Unmarshal([]byte(out), &created); err != nil || created.Data.ID == "" {
		t.Fatalf("created id: %q %v", out, err)
	}
	check("req.prompt", `{"text":"hi","delivery":"queue"}`)
	code, out = post("/api/session/ses_1/prompt", `{"text":"hi","delivery":"queue"}`)
	if code != 200 {
		t.Fatalf("prompt: %d %s", code, out)
	}
	check("resp.prompt", out)
	code, out = post("/api/session/ses_1/interrupt?resume=false", "")
	if code != 200 {
		t.Fatalf("interrupt: %d %s", code, out)
	}
	check("resp.interrupt", out)
	check("req.reply", `{"decision":"once"}`)
	if code, out = post("/api/session/ses_1/permission/per_1/reply", `{"decision":"once"}`); code != 204 || out != "" {
		t.Fatalf("reply: %d %q", code, out)
	}

	// The typed 404 bodies the adapter classifies by _tag carry every required field.
	if code, out, _ = doAt(t, s.srv.URL, "GET", "/api/session/nope/message", "", ""); code != 404 {
		t.Fatalf("unknown session: %d %s", code, out)
	}
	check("SessionNotFoundErrorEncoded", out)
	if code, out = post("/api/session/ses_1/permission/gone/reply", `{"decision":"once"}`); code != 404 {
		t.Fatalf("unknown permission: %d %s", code, out)
	}
	check("PermissionNotFoundErrorEncoded", out)
}

// The event route speaks the live envelope: server.connected first, then whatever Emit and
// Comment write, verbatim and in one write each. Requests records what the server was asked.
func TestOcstubV2Events(t *testing.T) {
	s := NewV2("")
	defer s.Close()
	s.FailActive(500)
	if code, _, _ := doAt(t, s.srv.URL, "GET", "/api/session/active", "", ""); code != 500 {
		t.Fatalf("FailActive(500): %d", code)
	}
	s.FailActive(0)
	resp, err := http.Get(s.srv.URL + "/api/event")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	br := bufio.NewReader(resp.Body)
	line := func() string {
		t.Helper()
		l, err := br.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	if got, want := line(), "data: {\"id\":\"evt_0\",\"created\":0,\"type\":\"server.connected\",\"data\":{}}\n"; got != want {
		t.Fatalf("first line %q, want %q", got, want)
	}
	line() // blank
	s.Emit(Frame("session.execution.started", map[string]string{"sessionID": "ses_1"}) + ":\n\n")
	var env struct {
		ID      string
		Created int
		Type    string
		Data    struct{ SessionID string }
	}
	if err := json.Unmarshal([]byte(strings.TrimPrefix(line(), "data: ")), &env); err != nil || env.Type != "session.execution.started" || env.Data.SessionID != "ses_1" || env.ID == "" {
		t.Fatalf("envelope %+v: %v", env, err)
	}
	line() // blank
	if got := line(); got != ":\n" {
		t.Fatalf("comment line %q", got)
	}
	line()
	s.Comment()
	if got := line(); got != ":\n" {
		t.Fatalf("Comment line %q", got)
	}
	if got := s.Requests(); !slices.Contains(got, "GET /api/event") || !slices.Contains(got, "GET /api/session/active") {
		t.Fatalf("Requests %v", got)
	}
}
