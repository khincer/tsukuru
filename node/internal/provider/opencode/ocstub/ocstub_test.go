package ocstub

import (
	"bufio"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

func do(t *testing.T, s *Stub, method, path, body, pw string) (int, string, http.Header) {
	t.Helper()
	req, _ := http.NewRequest(method, s.URL()+path, strings.NewReader(body))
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
