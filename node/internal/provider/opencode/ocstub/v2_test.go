package ocstub

import (
	"bufio"
	"encoding/json"
	"net/http"
	"os"
	"reflect"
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
	check("resp.sessionPermissions", get("/api/session/ses_1/permission"))
	check("resp.messages", get("/api/session/ses_1/message?limit=5&order=desc"))
	check("resp.session", get("/api/session/ses_1"))
	s.SeedUsage("ses_1", 0.42, 1000, 200, 50, 300, 40)
	check("resp.session", get("/api/session/ses_1"))

	// Request bodies the adapter will send are valid, and the stub accepts them.
	reqCreate := `{"permissions":[{"action":"bash","resource":"*","effect":"allow"}]}`
	check("req.createSession", reqCreate)
	code, out := post("/api/session", reqCreate)
	if code != 200 {
		t.Fatalf("POST /api/session: %d %s", code, out)
	}
	check("resp.createSession", out)
	// A session created in a folder (location.directory) serves that folder.
	reqIn := `{"location":{"directory":"C:\\work\\repo"},"permissions":[]}`
	check("req.createSession", reqIn)
	code, in := post("/api/session", reqIn)
	if code != 200 || !strings.Contains(in, `"directory":"C:\\work\\repo"`) {
		t.Fatalf("POST /api/session in a folder: %d %s", code, in)
	}
	check("resp.createSession", in)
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
	check("req.reply", `{"decision":"once"}`)
	if code, out = post("/api/session/ses_1/permission/per_1/reply", `{"decision":"once"}`); code != 204 || out != "" {
		t.Fatalf("reply: %d %q", code, out)
	}
	code, out = post("/api/session/ses_1/interrupt?resume=false", "")
	if code != 200 {
		t.Fatalf("interrupt: %d %s", code, out)
	}
	check("resp.interrupt", out)

	// The typed 404 bodies the adapter classifies by _tag carry every required field.
	if code, out, _ = doAt(t, s.srv.URL, "GET", "/api/session/nope/message", "", ""); code != 404 {
		t.Fatalf("unknown session: %d %s", code, out)
	}
	check("SessionNotFoundErrorEncoded", out)
	if code, out, _ = doAt(t, s.srv.URL, "GET", "/api/session/nope", "", ""); code != 404 {
		t.Fatalf("unknown session detail: %d %s", code, out)
	}
	check("SessionNotFoundErrorEncoded", out)
	if code, out = post("/api/session/ses_1/permission/gone/reply", `{"decision":"once"}`); code != 404 {
		t.Fatalf("unknown permission: %d %s", code, out)
	}
	check("PermissionNotFoundErrorEncoded", out)
}

// GET /api/session/{id} answers the Session.Info of a known session: zeros by default, the
// SeedUsage values when seeded; an unknown session is 404 SessionNotFoundError.
func TestV2StubSessionDetailServesSeededUsage(t *testing.T) {
	s := NewV2("")
	defer s.Close()
	s.AddSession("ses_1")
	s.AddSession("ses_2")
	s.SeedUsage("ses_1", 0.42, 1000, 200, 50, 300, 40)
	read := func(sid string) (code int, info struct {
		Data struct {
			ID     string
			Cost   float64
			Tokens struct {
				Input, Output, Reasoning int
				Cache                    struct{ Read, Write int }
			}
		}
	}) {
		t.Helper()
		code, body, _ := doAt(t, s.srv.URL, "GET", "/api/session/"+sid, "", "")
		json.Unmarshal([]byte(body), &info)
		return code, info
	}
	code, got := read("ses_1")
	if code != 200 || got.Data.ID != "ses_1" || got.Data.Cost != 0.42 || got.Data.Tokens.Input != 1000 || got.Data.Tokens.Output != 200 ||
		got.Data.Tokens.Reasoning != 50 || got.Data.Tokens.Cache.Read != 300 || got.Data.Tokens.Cache.Write != 40 {
		t.Errorf("seeded session: %d %+v", code, got)
	}
	if code, got = read("ses_2"); code != 200 || got.Data.Cost != 0 || got.Data.Tokens.Input != 0 {
		t.Errorf("unseeded session: %d %+v, want zeros", code, got)
	}
	if code, _ = read("ses_none"); code != 404 {
		t.Errorf("unknown session: %d, want 404", code)
	}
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

// The stub enforces the live server's message paging: a 200 cap (400 InvalidRequestError
// above it), a default page of 50, cursor.next continuing toward older messages, and a
// cursor that must not be combined with order.
func TestV2StubMessagesCursorPaging(t *testing.T) {
	s := NewV2("")
	defer s.Close()
	s.SeedMessages("ses_1", 450)
	type page struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
		Cursor struct {
			Next string `json:"next"`
		} `json:"cursor"`
	}
	get := func(q string) (int, page, string) {
		t.Helper()
		code, body, _ := doAt(t, s.srv.URL, "GET", "/api/session/ses_1/message?"+q, "", "")
		var p page
		json.Unmarshal([]byte(body), &p)
		return code, p, body
	}

	code, _, body := get("limit=201&order=desc")
	if code != 400 || !strings.Contains(body, `"_tag":"InvalidRequestError"`) || !strings.Contains(body, `"kind"`) || !strings.Contains(body, `"message"`) {
		t.Errorf("limit 201: %d %s, want 400 InvalidRequestError with kind and message", code, body)
	}
	if code, p, _ := get("order=desc"); code != 200 || len(p.Data) != 50 {
		t.Errorf("default page = %d items (%d), want 50", len(p.Data), code)
	}
	code, p1, _ := get("limit=200&order=desc")
	if code != 200 || len(p1.Data) != 200 || p1.Data[0].ID != "msg_450" || p1.Data[199].ID != "msg_251" || p1.Cursor.Next == "" {
		t.Fatalf("first page: %d len=%d next=%q", code, len(p1.Data), p1.Cursor.Next)
	}
	code, p2, _ := get("limit=200&cursor=" + p1.Cursor.Next)
	if code != 200 || len(p2.Data) != 200 || p2.Data[0].ID != "msg_250" || p2.Data[199].ID != "msg_51" || p2.Cursor.Next == "" {
		t.Fatalf("second page: %d len=%d next=%q", code, len(p2.Data), p2.Cursor.Next)
	}
	code, p3, _ := get("limit=200&cursor=" + p2.Cursor.Next)
	if code != 200 || len(p3.Data) != 50 || p3.Data[49].ID != "msg_1" || p3.Cursor.Next != "" {
		t.Errorf("last page: %d len=%d next=%q, want 50 items and no next", code, len(p3.Data), p3.Cursor.Next)
	}
	if code, _, body := get("limit=10&order=desc&cursor=" + p1.Cursor.Next); code != 400 || !strings.Contains(body, `"_tag":"InvalidCursorError"`) {
		t.Errorf("cursor with order: %d %s, want 400 InvalidCursorError", code, body)
	}
}

// The per-session permission list answers only the session's own pending requests, and an
// unknown session is 404 SessionNotFoundError. Interrupt models the live auto-removal: the
// session's pending permissions go, it stops being active, its newest message becomes an
// interrupted idle message, and session.execution.interrupted (no permission.replied) is emitted.
func TestV2StubSessionPermissionsAndInterrupt(t *testing.T) {
	s := NewV2("")
	defer s.Close()
	s.Ask("ses_1", "per_1")
	s.Ask("ses_2", "per_2")
	s.Ask("ses_1", "per_0")
	list := func(sid string) (int, string) {
		t.Helper()
		code, body, _ := doAt(t, s.srv.URL, "GET", "/api/session/"+sid+"/permission", "", "")
		return code, body
	}
	var got struct {
		Data []struct{ ID, SessionID string }
	}
	code, body := list("ses_1")
	if err := json.Unmarshal([]byte(body), &got); err != nil || code != 200 || len(got.Data) != 2 || got.Data[0].ID != "per_0" || got.Data[1].ID != "per_1" || got.Data[0].SessionID != "ses_1" {
		t.Fatalf("ses_1 list: %d %s (%v)", code, body, err)
	}
	if code, body = list("ses_none"); code != 404 || !strings.Contains(body, `"SessionNotFoundError"`) || !strings.Contains(body, `"ses_none"`) {
		t.Fatalf("unknown session: %d %s", code, body)
	}

	resp, err := http.Get(s.srv.URL + "/api/event")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	br := bufio.NewReader(resp.Body)
	for i := 0; i < 2; i++ { // server.connected and its blank line
		if _, err := br.ReadString('\n'); err != nil {
			t.Fatal(err)
		}
	}
	s.Interrupt("ses_1")
	line, err := br.ReadString('\n')
	if err != nil || !strings.Contains(line, `"session.execution.interrupted"`) || !strings.Contains(line, `"sessionID":"ses_1"`) || strings.Contains(line, "permission.replied") {
		t.Fatalf("frame %q: %v", line, err)
	}
	if _, body = list("ses_1"); !strings.Contains(body, `"data":[]`) {
		t.Errorf("ses_1 still has permissions: %s", body)
	}
	if _, body = list("ses_2"); !strings.Contains(body, "per_2") {
		t.Errorf("ses_2 lost its permission: %s", body)
	}
	_, active, _ := doAt(t, s.srv.URL, "GET", "/api/session/active", "", "")
	if strings.Contains(active, "ses_1") || !strings.Contains(active, "ses_2") {
		t.Errorf("active after Interrupt: %s", active)
	}
	_, msgs, _ := doAt(t, s.srv.URL, "GET", "/api/session/ses_1/message?limit=1&order=desc", "", "")
	if !strings.Contains(msgs, `"outcome":"interrupted"`) || !strings.Contains(msgs, `"type":"idle"`) {
		t.Errorf("newest message: %s", msgs)
	}
	_, other, _ := doAt(t, s.srv.URL, "GET", "/api/session/ses_2/message?limit=1&order=desc", "", "")
	if !strings.Contains(other, `"outcome":"succeeded"`) {
		t.Errorf("other session's message changed: %s", other)
	}

	// Forget removes a session entirely; Activate lists a session as active without a record.
	s.Forget("ses_2")
	if code, _ = list("ses_2"); code != 404 {
		t.Errorf("forgotten session list: %d", code)
	}
	s.Activate("ghost")
	_, active, _ = doAt(t, s.srv.URL, "GET", "/api/session/active", "", "")
	if !strings.Contains(active, "ghost") || strings.Contains(active, "ses_2") {
		t.Errorf("active after Forget/Activate: %s", active)
	}
	if code, _ = list("ghost"); code != 404 {
		t.Errorf("ghost list: %d", code)
	}
}

// Finish ends a run as the live server does: the session stops being active and its newest
// message is a new idle message carrying the outcome and, for a failed run, the error.
func TestV2StubFinish(t *testing.T) {
	s := NewV2("")
	defer s.Close()
	s.Ask("ses_1", "per_1")
	newest := func() string {
		t.Helper()
		_, body, _ := doAt(t, s.srv.URL, "GET", "/api/session/ses_1/message?limit=1&order=desc", "", "")
		return body
	}
	before := newest()
	s.Finish("ses_1", "failed", "boom")
	after := newest()
	if before == after || !strings.Contains(after, `"outcome":"failed"`) || !strings.Contains(after, `"type":"idle"`) ||
		!strings.Contains(after, `"error":{"message":"boom","type":"ProviderError"}`) {
		t.Fatalf("newest message after Finish: %s (before %s)", after, before)
	}
	_, active, _ := doAt(t, s.srv.URL, "GET", "/api/session/active", "", "")
	if strings.Contains(active, "ses_1") {
		t.Errorf("active after Finish: %s", active)
	}
	s.Finish("ses_1", "succeeded", "")
	again := newest()
	if strings.Contains(again, `"error"`) || !strings.Contains(again, `"outcome":"succeeded"`) {
		t.Errorf("second Finish: %s", again)
	}
	// Every run writes its own idle message: the detector tells runs apart by this id.
	idOf := func(body string) string {
		t.Helper()
		var page struct {
			Data []struct {
				ID string `json:"id"`
			} `json:"data"`
		}
		if err := json.Unmarshal([]byte(body), &page); err != nil || len(page.Data) != 1 || page.Data[0].ID == "" {
			t.Fatalf("newest message page %s: %v", body, err)
		}
		return page.Data[0].ID
	}
	if idOf(after) == idOf(again) {
		t.Errorf("both Finish calls wrote idle id %s, want a new id per run", idOf(after))
	}
}

// The action routes answer as the live server does: a prompt to an unknown session is 404
// SessionNotFoundError, a conflicting one 409, an interrupt of a running session is
// {interrupted:true} and removes its pending permissions, an idle one is {interrupted:false}, an
// unknown one 404; a reply must name the owning session. Bodies records what the server was sent.
func TestV2StubActionRoutes(t *testing.T) {
	s := NewV2("")
	defer s.Close()
	s.Ask("ses_1", "per_1")
	s.AddSession("ses_idle")
	post := func(path, body string) (int, string) {
		t.Helper()
		code, out, _ := doAt(t, s.srv.URL, "POST", path, body, "")
		return code, out
	}
	if code, out := post("/api/session/ses_none/prompt", `{"text":"x"}`); code != 404 || !strings.Contains(out, `"SessionNotFoundError"`) {
		t.Errorf("prompt unknown: %d %s", code, out)
	}
	s.Conflict("ses_idle")
	if code, out := post("/api/session/ses_idle/prompt", `{"text":"x"}`); code != 409 || !strings.Contains(out, `"ConflictError"`) {
		t.Errorf("prompt conflict: %d %s", code, out)
	}
	if code, out := post("/api/session/ses_idle/interrupt?resume=false", ""); code != 200 || out != `{"interrupted":false}` {
		t.Errorf("interrupt idle: %d %s", code, out)
	}
	if code, out := post("/api/session/ses_none/interrupt?resume=false", ""); code != 404 || !strings.Contains(out, `"SessionNotFoundError"`) {
		t.Errorf("interrupt unknown: %d %s", code, out)
	}
	if code, out := post("/api/session/ses_2/permission/per_1/reply", `{"decision":"once"}`); code != 404 || !strings.Contains(out, `"PermissionNotFoundError"`) {
		t.Errorf("reply under another session: %d %s", code, out)
	}
	if code, out := post("/api/session/ses_1/interrupt?resume=false", ""); code != 200 || out != `{"interrupted":true}` {
		t.Errorf("interrupt running: %d %s", code, out)
	}
	if code, out := post("/api/session/ses_1/permission/per_1/reply", `{"decision":"once"}`); code != 404 || !strings.Contains(out, `"PermissionNotFoundError"`) {
		t.Errorf("reply after the interrupt removed it: %d %s", code, out)
	}
	want := []string{
		`POST /api/session/ses_none/prompt {"text":"x"}`,
		`POST /api/session/ses_idle/prompt {"text":"x"}`,
		`POST /api/session/ses_idle/interrupt?resume=false `,
	}
	if got := s.Bodies(); len(got) < len(want) || !reflect.DeepEqual(got[:len(want)], want) {
		t.Errorf("Bodies = %q, want it to start with %q", got, want)
	}
}
