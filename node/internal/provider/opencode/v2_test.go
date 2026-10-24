package opencode

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"tsukuru/node/internal/provider"
	"tsukuru/node/internal/provider/opencode/ocstub"
)

func TestV2StubsReturnUnsupported(t *testing.T) {
	var b backend = v2{newClient("http://127.0.0.1:1", "")}
	calls := map[string]func() error{
		"reply":     func() error { return b.reply(bg, "s1", "p1", provider.Once) },
		"prompt":    func() error { return b.prompt(bg, "s1", "hi") },
		"interrupt": func() error { return b.interrupt(bg, "s1") },
	}
	for op, call := range calls {
		err := call()
		if !errors.Is(err, errors.ErrUnsupported) {
			t.Errorf("%s: err = %v, want ErrUnsupported", op, err)
		}
		if want := "opencode: v2 " + op + ": "; err == nil || !strings.HasPrefix(err.Error(), want) {
			t.Errorf("%s: err = %v, want prefix %q", op, err, want)
		}
	}
	// idle has no error to return: it is the v2 silence limit.
	if got := b.idle(); got != 45*time.Second || idleV2 != 45*time.Second {
		t.Errorf("idle() = %v, idleV2 = %v, want 45s (three heartbeats)", got, idleV2)
	}
}

// v2Canned answers every request with status and body and records the last request.
func v2Canned(t *testing.T, status int, body string) (v2, *http.Request) {
	t.Helper()
	got := new(http.Request)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*got = *r
		w.WriteHeader(status)
		w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return v2{newClient(srv.URL, "")}, got
}

func TestV2SessionsMapping(t *testing.T) {
	b, req := v2Canned(t, 200, `{"data":[
{"id":"ses_1","projectID":"prj_1","title":"First","cost":0,"time":{"created":10,"updated":20},"location":{"directory":"/work/a"},"extra":1},
{"id":"ses_2","projectID":"prj_2","title":"Second","cost":0,"time":{"created":30,"updated":40},"location":{"directory":"/work/b"}}],"cursor":{}}`)
	got, err := b.sessions(bg)
	if err != nil {
		t.Fatal(err)
	}
	want := []provider.Session{
		{ID: "ses_1", ProjectID: "prj_1", Directory: "/work/a", Title: "First", Updated: 20},
		{ID: "ses_2", ProjectID: "prj_2", Directory: "/work/b", Title: "Second", Updated: 40},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %+v\nwant %+v", got, want)
	}
	if got := req.Method + " " + req.URL.RequestURI(); got != "GET /api/session?limit=50&order=desc" {
		t.Errorf("request %q, want the newest 50", got)
	}
	empty, _ := v2Canned(t, 200, `{"data":[],"cursor":{}}`)
	if got, err := empty.sessions(bg); err != nil || len(got) != 0 {
		t.Errorf("empty list: %+v %v", got, err)
	}
}

func TestV2StatusAllActiveBusy(t *testing.T) {
	stub := ocstub.NewV2("")
	defer stub.Close()
	stub.AddSession("s_idle")
	stub.Ask("s_run", "per_1")
	got, err := v2{newClient(stub.URL(), "")}.status(bg)
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]struct{ Type string }{"s_run": {"busy"}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	// Presence is activity: whatever the entry's own type says, it is busy.
	canned, _ := v2Canned(t, 200, `{"data":{"ses_a":{"type":"running"},"ses_b":{"type":"other"}}}`)
	got, err = canned.status(bg)
	if want := map[string]struct{ Type string }{"ses_a": {"busy"}, "ses_b": {"busy"}}; err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v %v, want %+v", got, err, want)
	}
	none, _ := v2Canned(t, 200, `{"data":{}}`)
	if got, err := none.status(bg); err != nil || len(got) != 0 {
		t.Fatalf("no active: %+v %v", got, err)
	}
}

// noRaw drops each request body, leaving id and session for a comparison.
func noRaw(ps []perm) []perm {
	out := make([]perm, len(ps))
	for i, p := range ps {
		out[i] = perm{ID: p.ID, SessionID: p.SessionID}
	}
	return out
}

// Raw (the full request) arrives with the event slice; the list carries id and session. A nil
// sids asks every active session, one per-session request each, in sorted order.
func TestV2PermissionsTwoActiveSessions(t *testing.T) {
	stub := ocstub.NewV2("")
	defer stub.Close()
	stub.Ask("s1", "per_2")
	stub.Ask("s2", "per_1")
	stub.Ask("s2", "per_0")
	b := v2{newClient(stub.URL(), "")}
	want := []perm{{ID: "per_0", SessionID: "s2"}, {ID: "per_1", SessionID: "s2"}, {ID: "per_2", SessionID: "s1"}}
	got, err := b.permissions(bg, nil)
	if err != nil || !reflect.DeepEqual(noRaw(got), want) {
		t.Fatalf("nil sids: got %+v %v, want %+v", got, err, want)
	}
	reqs := stub.Requests()
	if want := []string{"GET /api/session/active", "GET /api/session/s1/permission", "GET /api/session/s2/permission"}; !reflect.DeepEqual(reqs, want) {
		t.Fatalf("requests %v, want %v", reqs, want)
	}
	if hits(stub, "GET /api/permission/request") != 0 {
		t.Error("the location-scoped list must not be used")
	}
}

// Listed sids are asked once each, sorted; an empty (non-nil) list asks nothing.
func TestV2PermissionsListedSidsSortedDeduped(t *testing.T) {
	stub := ocstub.NewV2("")
	defer stub.Close()
	stub.Ask("s1", "per_1")
	stub.Ask("s2", "per_2")
	stub.Ask("s3", "per_3")
	b := v2{newClient(stub.URL(), "")}
	got, err := b.permissions(bg, []string{"s2", "s1", "s2"})
	if want := []perm{{ID: "per_1", SessionID: "s1"}, {ID: "per_2", SessionID: "s2"}}; err != nil || !reflect.DeepEqual(noRaw(got), want) {
		t.Fatalf("got %+v %v, want %+v", got, err, want)
	}
	if want := []string{"GET /api/session/s1/permission", "GET /api/session/s2/permission"}; !reflect.DeepEqual(stub.Requests(), want) {
		t.Fatalf("requests %v, want %v", stub.Requests(), want)
	}
	n := len(stub.Requests())
	if got, err := b.permissions(bg, []string{}); err != nil || len(got) != 0 || len(stub.Requests()) != n {
		t.Fatalf("empty sids: %+v %v, %d new requests", got, err, len(stub.Requests())-n)
	}
}

// A request listed under two sessions is returned once.
func TestV2PermissionsDedupedByID(t *testing.T) {
	b, _ := v2Canned(t, 200, `{"data":[{"id":"per_1","sessionID":"s1"}]}`)
	got, err := b.permissions(bg, []string{"s1", "s2"})
	if want := []perm{{ID: "per_1", SessionID: "s1"}}; err != nil || !reflect.DeepEqual(noRaw(got), want) {
		t.Fatalf("got %+v %v, want %+v", got, err, want)
	}
}

// A session the server no longer has (and does not list as active) owns no permissions.
func TestV2PermissionsSessionGoneNone(t *testing.T) {
	stub := ocstub.NewV2("")
	defer stub.Close()
	stub.Ask("s1", "per_1")
	stub.Ask("s2", "per_2")
	stub.Forget("s1")
	got, err := v2{newClient(stub.URL(), "")}.permissions(bg, []string{"s1", "s2", "never"})
	if want := []perm{{ID: "per_2", SessionID: "s2"}}; err != nil || !reflect.DeepEqual(noRaw(got), want) {
		t.Fatalf("got %+v %v, want only s2's", got, err)
	}
}

// An active session that answers 404 SessionNotFoundError is an inconsistent server, not a
// gone session: the read fails (design gate 1), so nothing downstream can read it as resolved.
func TestV2PermissionsActiveSid404Fails(t *testing.T) {
	stub := ocstub.NewV2("")
	defer stub.Close()
	stub.Ask("s2", "per_2")
	stub.Activate("ghost")
	got, err := v2{newClient(stub.URL(), "")}.permissions(bg, []string{"ghost", "s2"})
	if err == nil || !sessionGone(err) || got != nil {
		t.Fatalf("got %+v %v, want the 404 as an error", got, err)
	}
}

// A gone session counts as "none" only when the active list proves it inactive. If that
// re-read fails, the read fails: a swallowed error would turn a pending permission into a
// false replied.
func TestV2PermissionsGuardReReadFails(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/session/active" {
			w.WriteHeader(500)
			w.Write([]byte(`{"_tag":"Boom"}`))
			return
		}
		w.WriteHeader(404)
		w.Write([]byte(`{"_tag":"SessionNotFoundError","sessionID":"s1","message":"m"}`))
	}))
	defer srv.Close()
	got, err := v2{newClient(srv.URL, "")}.permissions(bg, []string{"s1"})
	if err == nil || sessionGone(err) || got != nil {
		t.Fatalf("got %+v %v, want the failed active re-read as the error", got, err)
	}
}

// Anything but a gone session fails the read: a 404 LocationNotFoundError (a missing
// directory, not a missing session), a server error, a bad body.
func TestV2PermissionsLocationNotFoundFails(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		body   string
	}{
		"location": {404, `{"_tag":"LocationNotFoundError","location":{"directory":"/x"},"message":"m"}`},
		"server":   {500, `{"_tag":"Boom"}`},
		"bad body": {200, `not json`},
	} {
		b, _ := v2Canned(t, tc.status, tc.body)
		got, err := b.permissions(bg, []string{"s1"})
		if err == nil || got != nil || (name == "location" && sessionGone(err)) {
			t.Errorf("%s: got %+v %v, want an error that is not a gone session", name, got, err)
		}
	}
}

func TestV2LastRunOutcomes(t *testing.T) {
	idle := func(fields string) string {
		return `{"data":[{"id":"msg_9","type":"idle","time":{"created":9},` + fields + `}],"cursor":{}}`
	}
	tests := []struct {
		name, body, id, err string
	}{
		{"failed with error", idle(`"outcome":"failed","error":{"type":"ProviderAuthError","message":"boom"}`), "msg_9", `{"name":"ProviderAuthError","data":{"message":"boom"}}`},
		{"failed without error", idle(`"outcome":"failed"`), "msg_9", `{"name":"UnknownError","data":{"message":"OpenCode reported a failed run without an error"}}`},
		{"interrupted", idle(`"outcome":"interrupted"`), "msg_9", `{"name":"MessageAbortedError","data":{"message":"Aborted"}}`},
		{"succeeded", idle(`"outcome":"succeeded"`), "msg_9", ""},
		{"newest not idle", `{"data":[{"id":"msg_5","type":"user","text":"hi","time":{"created":5}}],"cursor":{}}`, "", ""},
		{"no messages", `{"data":[],"cursor":{}}`, "", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			b, req := v2Canned(t, 200, tc.body)
			got, err := b.lastRun(bg, "ses 1")
			if err != nil {
				t.Fatal(err)
			}
			if got.ID != tc.id || string(got.Err) != tc.err {
				t.Errorf("got {%q %s}, want {%q %s}", got.ID, got.Err, tc.id, tc.err)
			}
			if got := req.Method + " " + req.URL.RequestURI(); got != "GET /api/session/ses%201/message?limit=1&order=desc" {
				t.Errorf("request %q", got)
			}
		})
	}

	stub := ocstub.NewV2("")
	defer stub.Close()
	stub.AddSession("s1")
	b := v2{newClient(stub.URL(), "")}
	if got, err := b.lastRun(bg, "s1"); err != nil || got.ID != "msg_2" || got.Err != nil {
		t.Errorf("stub succeeded run: %+v %v", got, err)
	}
	if _, err := b.lastRun(bg, "nope"); !sessionGone(err) {
		t.Errorf("unknown session: %v, want sessionGone", err)
	}
	locErr, _ := v2Canned(t, 404, `{"_tag":"LocationNotFoundError","message":"x"}`)
	if _, err := locErr.lastRun(bg, "s1"); err == nil || sessionGone(err) {
		t.Errorf("LocationNotFoundError must stay a plain error: %v", err)
	}
}

func TestV2CreateSessionRules(t *testing.T) {
	var body string
	var req *http.Request
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		req = r
		var raw json.RawMessage
		json.NewDecoder(r.Body).Decode(&raw)
		body = string(raw)
		w.Write([]byte(`{"data":{"id":"ses_new","projectID":"p","cost":0}}`))
	}))
	defer srv.Close()
	b := v2{newClient(srv.URL, "")}
	id, err := b.createSession(bg, []Rule{{Permission: "bash", Pattern: "*", Action: "ask"}, {Permission: "read", Pattern: "/x", Action: "allow"}})
	if err != nil || id != "ses_new" {
		t.Fatalf("id %q err %v", id, err)
	}
	if want := `{"permissions":[{"action":"bash","resource":"*","effect":"ask"},{"action":"read","resource":"/x","effect":"allow"}]}`; body != want {
		t.Errorf("body %s, want %s", body, want)
	}
	if req.Method != "POST" || req.URL.Path != "/api/session" {
		t.Errorf("request %s %s", req.Method, req.URL.Path)
	}
	// No rules still sends a valid body.
	if _, err := b.createSession(bg, nil); err != nil || body != `{"permissions":[]}` {
		t.Errorf("no rules: %q %v", body, err)
	}
}

// The password lives in the Authorization header only: never in the URL, and never in an
// error, including the credential failure.
func TestV2ReadsHeaderAuthOnly(t *testing.T) {
	const pw = "s3cret-pw"
	var auths, uris []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auths = append(auths, r.Header.Get("Authorization"))
		uris = append(uris, r.URL.String())
		switch {
		case r.Method == "POST":
			w.Write([]byte(`{"data":{"id":"ses_1"}}`))
		case r.URL.Path == "/api/session/active":
			w.Write([]byte(`{"data":{}}`))
		default:
			w.Write([]byte(`{"data":[],"cursor":{}}`))
		}
	}))
	defer srv.Close()
	reads := func(b v2) map[string]error {
		_, e1 := b.sessions(bg)
		_, e2 := b.status(bg)
		_, e3 := b.permissions(bg, []string{"s1"})
		_, e4 := b.lastRun(bg, "s1")
		_, e5 := b.createSession(bg, nil)
		return map[string]error{"sessions": e1, "status": e2, "permissions": e3, "lastRun": e4, "createSession": e5}
	}
	for op, err := range reads(v2{newClient(srv.URL, pw)}) {
		if err != nil {
			t.Errorf("%s: %v", op, err)
		}
	}
	if len(auths) != 5 {
		t.Fatalf("requests = %d, want 5", len(auths))
	}
	for i, a := range auths {
		r := &http.Request{Header: http.Header{"Authorization": {a}}}
		if u, p, ok := r.BasicAuth(); !ok || u != "opencode" || p != pw {
			t.Errorf("request %d: Authorization %q", i, a)
		}
		if strings.Contains(uris[i], pw) {
			t.Errorf("request %d: password in URL %q", i, uris[i])
		}
	}

	stub := ocstub.NewV2("right")
	defer stub.Close()
	stub.AddSession("s1")
	for op, err := range reads(v2{newClient(stub.URL(), "wrong-secret")}) {
		if !errors.Is(err, errUnauthorized) || !strings.Contains(err.Error(), "401") || strings.Contains(err.Error(), "wrong-secret") {
			t.Errorf("%s wrong password: %v", op, err)
		}
	}
}

// time.updated is a JSON number: a fractional value must not fail the whole list.
func TestV2SessionsFractionalUpdated(t *testing.T) {
	b, _ := v2Canned(t, 200, `{"data":[
{"id":"ses_1","projectID":"p","title":"A","time":{"created":1,"updated":1700000000123.75},"location":{"directory":"/a"}},
{"id":"ses_2","projectID":"p","title":"B","time":{"created":1,"updated":1.7e12},"location":{"directory":"/b"}}]}`)
	got, err := b.sessions(bg)
	if err != nil || len(got) != 2 {
		t.Fatalf("got %+v %v", got, err)
	}
	if got[0].Updated != 1700000000123 || got[1].Updated != 1700000000000 {
		t.Errorf("Updated = %d, %d, want 1700000000123, 1700000000000", got[0].Updated, got[1].Updated)
	}
}
