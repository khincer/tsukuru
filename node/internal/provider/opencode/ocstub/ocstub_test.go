package ocstub

import (
	"bufio"
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

func do(t *testing.T, s *Stub, method, path, body, pw string) (int, string, http.Header) {
	t.Helper()
	return doAt(t, s.URL(), method, path, body, pw)
}

// doAt sends one request to base and returns status, trimmed body and headers.
func doAt(t *testing.T, base, method, path, body, pw string) (int, string, http.Header) {
	t.Helper()
	req, _ := http.NewRequest(method, base+path, strings.NewReader(body))
	if pw != "" {
		req.SetBasicAuth("opencode", pw)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, strings.TrimSpace(string(b)), resp.Header
}

func TestAuth(t *testing.T) {
	s := New("pw")
	defer s.Close()
	if code, _, h := do(t, s, "GET", "/global/health", "", "wrong"); code != 401 || h.Get("WWW-Authenticate") == "" {
		t.Fatalf("wrong pw: %d %v", code, h)
	}
	if code, _, _ := do(t, s, "GET", "/global/health", "", ""); code != 401 {
		t.Fatalf("no pw: %d", code)
	}
	if code, body, _ := do(t, s, "GET", "/global/health", "", "pw"); code != 200 || body != `{"healthy":true,"version":"1.18.33"}` {
		t.Fatalf("right pw: %d %s", code, body)
	}
	open := New("")
	defer open.Close()
	if code, _, _ := do(t, open, "GET", "/global/health", "", ""); code != 200 {
		t.Fatalf("New(\"\") must disable auth, got %d", code)
	}
}

func TestReplyFirstWriterWins(t *testing.T) {
	s := New("")
	defer s.Close()
	s.Ask("s1", "p1")
	s.Ask("s1", "p2")
	if got := s.Pending(); !reflect.DeepEqual(got, []string{"p1", "p2"}) {
		t.Fatalf("pending %v", got)
	}
	if code, body, _ := do(t, s, "GET", "/permission", "", ""); code != 200 || !strings.Contains(body, `"id":"p1"`) || !strings.Contains(body, `"id":"p2"`) {
		t.Fatalf("GET /permission: %d %s", code, body)
	}
	if code, body, _ := do(t, s, "GET", "/session/status", "", ""); code != 200 || body != `{"s1":{"type":"busy"}}` {
		t.Fatalf("GET /session/status: %d %s", code, body)
	}
	if code, _, _ := do(t, s, "POST", "/permission/p1/reply", `{"reply":"maybe"}`, ""); code != 400 {
		t.Fatalf("bad value: %d", code)
	}
	if code, body, _ := do(t, s, "POST", "/permission/p1/reply", `{"reply":"once"}`, ""); code != 200 || body != "true" {
		t.Fatalf("first reply: %d %s", code, body)
	}
	if code, body, _ := do(t, s, "POST", "/permission/p1/reply", `{"reply":"reject"}`, ""); code != 404 || !strings.Contains(body, "PermissionNotFoundError") {
		t.Fatalf("second reply: %d %s", code, body)
	}
	s.ResolveExternally("p2")
	if code, _, _ := do(t, s, "POST", "/permission/p2/reply", `{"reply":"once"}`, ""); code != 404 {
		t.Fatalf("reply after TUI: %d", code)
	}
	if s.Replies() != 1 || len(s.Pending()) != 0 {
		t.Fatalf("replies %d pending %v", s.Replies(), s.Pending())
	}
	// the reply emptied s1's busy state (idle), so the status map is empty again
	if _, body, _ := do(t, s, "GET", "/session/status", "", ""); body != `{}` {
		t.Fatalf("status after reply: %s", body)
	}
}

func TestFailRepliesAndAbort(t *testing.T) {
	s := New("")
	defer s.Close()
	s.Ask("s1", "p1")
	s.FailReplies(503)
	if code, body, _ := do(t, s, "POST", "/permission/p1/reply", `{"reply":"once"}`, ""); code != 503 || !strings.Contains(body, "StubFailure") {
		t.Fatalf("failing reply: %d %s", code, body)
	}
	if s.Replies() != 0 || !reflect.DeepEqual(s.Pending(), []string{"p1"}) {
		t.Fatalf("failed reply must not resolve: replies %d pending %v", s.Replies(), s.Pending())
	}
	if code, body, _ := do(t, s, "POST", "/session/s1/abort", "", ""); code != 200 || body != "true" {
		t.Fatalf("abort: %d %s", code, body)
	}
	if code, _, _ := do(t, s, "POST", "/session/s1/prompt_async", `{}`, ""); code != 204 {
		t.Fatalf("prompt_async: %d", code)
	}
}

// open subscribes to /event and returns the status code and the body reader.
func open(t *testing.T, s *Stub) (int, *bufio.Reader, io.Closer) {
	t.Helper()
	resp, err := http.Get(s.URL() + "/event")
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, bufio.NewReader(resp.Body), resp.Body
}

func TestDropStream(t *testing.T) {
	s := New("")
	defer s.Close()
	code, br, body := open(t, s)
	defer body.Close()
	if line, _ := br.ReadString('\n'); code != 200 || !strings.Contains(line, "server.connected") || s.Subscriptions() != 1 {
		t.Fatalf("first subscribe: %d %q subs=%d", code, line, s.Subscriptions())
	}
	s.DropStream(func() {
		if _, err := io.ReadAll(br); err != nil { // the stream ends cleanly: EOF, not a hang
			t.Errorf("stream did not end: %v", err)
		}
		if code, _, b := open(t, s); code != 503 {
			t.Errorf("/event while dropping: %d", code)
		} else {
			b.Close()
		}
		s.Ask("s1", "p1") // emitted while nobody listens
	})
	code, br, body2 := open(t, s)
	defer body2.Close()
	if code != 200 || s.Subscriptions() != 2 {
		t.Fatalf("after drop: %d subs=%d", code, s.Subscriptions())
	}
	if line, _ := br.ReadString('\n'); !strings.Contains(line, "server.connected") {
		t.Fatalf("got %q", line)
	}
	br.ReadString('\n') // blank line ending the frame
	s.Idle("s1")        // the new stream receives frames again; p1's ask was never replayed
	if line, _ := br.ReadString('\n'); !strings.Contains(line, `"session.status"`) {
		t.Fatalf("got %q", line)
	}
}

// GET /session lists seeded sessions plus sids first seen through Ask or POST /session,
// each once, with every field OpenCode 1.18.33 marks required.
func TestGetSession(t *testing.T) {
	s := New("")
	defer s.Close()
	if code, body, _ := do(t, s, "GET", "/session", "", ""); code != 200 || body != "[]" {
		t.Fatalf("empty: %d %s", code, body)
	}
	s.AddSession("seed")
	s.Ask("asked", "p1")
	s.Ask("asked", "p2") // same session: listed once
	s.AddSession("seed") // seeding twice: still once
	code, body, _ := do(t, s, "POST", "/session", `{}`, "")
	if code != 200 {
		t.Fatalf("POST /session: %d %s", code, body)
	}
	var created struct{ ID string }
	json.Unmarshal([]byte(body), &created)

	code, body, _ = do(t, s, "GET", "/session", "", "")
	var list []map[string]any
	if err := json.Unmarshal([]byte(body), &list); err != nil || code != 200 {
		t.Fatalf("GET /session: %d %s (%v)", code, body, err)
	}
	var ids []string
	for _, ses := range list {
		for _, k := range []string{"id", "slug", "projectID", "directory", "title", "version"} {
			if v, ok := ses[k].(string); !ok || v == "" {
				t.Errorf("session %v: %q missing or empty", ses["id"], k)
			}
		}
		tm, _ := ses["time"].(map[string]any)
		for _, k := range []string{"created", "updated"} {
			if _, ok := tm[k].(float64); !ok {
				t.Errorf("session %v: time.%s missing", ses["id"], k)
			}
		}
		ids = append(ids, ses["id"].(string))
	}
	if want := []string{"seed", "asked", created.ID}; !reflect.DeepEqual(ids, want) {
		t.Fatalf("ids %v, want %v", ids, want)
	}
}

func TestPromptsCounted(t *testing.T) {
	s := New("")
	defer s.Close()
	if s.Prompts() != 0 {
		t.Fatalf("prompts %d before any", s.Prompts())
	}
	for range 2 {
		if code, _, _ := do(t, s, "POST", "/session/s1/prompt_async", `{}`, ""); code != 204 {
			t.Fatalf("prompt_async: %d", code)
		}
	}
	if s.Prompts() != 2 {
		t.Fatalf("prompts %d, want 2", s.Prompts())
	}
}

func TestAddSessionInAndListings(t *testing.T) {
	s := New("")
	defer s.Close()
	s.AddSession("plain")
	s.AddSessionIn("in", "prj_x")
	if s.Listings() != 0 {
		t.Fatalf("listings %d before any GET", s.Listings())
	}
	do(t, s, "POST", "/session", `{}`, "") // not a listing
	_, body, _ := do(t, s, "GET", "/session", "", "")
	var list []struct{ ID, ProjectID string }
	if err := json.Unmarshal([]byte(body), &list); err != nil || len(list) < 2 {
		t.Fatalf("list %s (%v)", body, err)
	}
	if list[0].ID != "plain" || list[0].ProjectID != "prj_stub" || list[1].ID != "in" || list[1].ProjectID != "prj_x" {
		t.Fatalf("list %+v", list)
	}
	do(t, s, "GET", "/session", "", "")
	if s.Listings() != 2 {
		t.Fatalf("listings %d, want 2", s.Listings())
	}
}

func TestMessages(t *testing.T) {
	s := New("")
	defer s.Close()
	if code, _, _ := do(t, s, "GET", "/session/nope/message", "", ""); code != 404 {
		t.Fatalf("unknown session: %d", code)
	}
	s.Ask("s1", "p1")
	roles := func() (string, string) {
		_, body, _ := do(t, s, "GET", "/session/s1/message", "", "")
		var msgs []struct {
			Info struct {
				Role  string
				Error json.RawMessage
			}
		}
		if err := json.Unmarshal([]byte(body), &msgs); err != nil || len(msgs) != 2 {
			t.Fatalf("messages %s: %v", body, err)
		}
		return msgs[0].Info.Role + "," + msgs[1].Info.Role, string(msgs[1].Info.Error)
	}
	if r, e := roles(); r != "user,assistant" || e != "" {
		t.Fatalf("clean: %s %q", r, e)
	}
	s.Fail("s1")
	if _, e := roles(); !strings.Contains(e, `"name":"MessageAbortedError"`) {
		t.Fatalf("after Fail: %q", e)
	}
	s.Ask("s1", "p2") // a new run clears the error
	if _, e := roles(); e != "" {
		t.Fatalf("after busy: %q", e)
	}
	do(t, s, "POST", "/session/s1/abort", "", "")
	if _, e := roles(); e == "" {
		t.Fatal("abort must record the error")
	}
	s.FailMessages(500)
	if code, _, _ := do(t, s, "GET", "/session/s1/message", "", ""); code != 500 {
		t.Fatalf("FailMessages(500): %d", code)
	}
	s.FailMessages(404)
	if code, _, _ := do(t, s, "GET", "/session/s1/message", "", ""); code != 404 {
		t.Fatalf("FailMessages(404): %d", code)
	}
}
