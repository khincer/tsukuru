package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"tsukuru/node/internal/commands"
	"tsukuru/node/internal/events"
	"tsukuru/node/internal/provider"
	"tsukuru/node/internal/provider/fake"
	"tsukuru/node/internal/schematest"
)

var ctx = context.Background()

// rig is the real handlers over an in-memory store, the real service and the fake provider.
type rig struct {
	t   *testing.T
	srv *Server
	st  *events.Store
	svc *commands.Service
	f   *fake.Fake
	p   provider.Provider
}

func newRig(t *testing.T, wrap ...func(*fake.Fake) provider.Provider) *rig {
	t.Helper()
	st, err := events.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	f := fake.New()
	var p provider.Provider = f
	if len(wrap) > 0 && wrap[0] != nil {
		p = wrap[0](f)
	}
	svc := commands.New(st, p, func() time.Time { return time.Unix(0, 0) })
	return &rig{t, New(cfg(), svc, st, p), st, svc, f, p}
}

// call sends an authenticated request through the full chain. POSTs default to a JSON
// content type; a kv pair with an empty value removes that header.
func (g *rig) call(method, path, body string, kv ...string) *httptest.ResponseRecorder {
	g.t.Helper()
	r := httptest.NewRequest(method, base+"/api/v1"+path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+tok)
	if method == "POST" {
		r.Header.Set("Content-Type", "application/json")
	}
	for i := 0; i < len(kv); i += 2 {
		if kv[i+1] == "" {
			r.Header.Del(kv[i])
		} else {
			r.Header.Set(kv[i], kv[i+1])
		}
	}
	rec := httptest.NewRecorder()
	g.srv.ServeHTTP(rec, r)
	return rec
}

// want asserts the status and that the body is JSON valid against the named schema
// (schema "" means an empty body).
func (g *rig) want(rec *httptest.ResponseRecorder, status int, schema string) {
	g.t.Helper()
	if rec.Code != status {
		g.t.Fatalf("status %d, want %d (body %q)", rec.Code, status, rec.Body)
	}
	if schema == "" {
		if rec.Body.Len() != 0 {
			g.t.Fatalf("status %d should have an empty body, got %q", status, rec.Body)
		}
		return
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		g.t.Fatalf("content-type %q, want application/json", ct)
	}
	if err := schematest.Valid(g.t, schema, rec.Body.Bytes()); err != nil {
		g.t.Fatalf("body does not match %s: %v\n%s", schema, err, rec.Body)
	}
}

func (g *rig) wantErr(rec *httptest.ResponseRecorder, status int, code string) {
	g.t.Helper()
	g.want(rec, status, "Error")
	var e struct{ Error struct{ Code string } }
	decode(g.t, rec, &e)
	if e.Error.Code != code {
		g.t.Fatalf("error code %q, want %q (body %q)", e.Error.Code, code, rec.Body)
	}
}

func decode(t *testing.T, rec *httptest.ResponseRecorder, v any) {
	t.Helper()
	if err := json.Unmarshal(rec.Body.Bytes(), v); err != nil {
		t.Fatalf("body %q: %v", rec.Body, err)
	}
}

func (g *rig) ingest(evs ...provider.Event) {
	g.t.Helper()
	for _, ev := range evs {
		if err := g.svc.Ingest(ctx, ev); err != nil {
			g.t.Fatal(err)
		}
	}
}

func asked(pid, sid string) provider.Event {
	return provider.Event{Type: provider.PermissionAsked, SessionID: sid, PermissionID: pid, Raw: []byte(`{"tool":"bash"}`)}
}

func replied(pid, sid string) provider.Event {
	return provider.Event{Type: provider.PermissionReplied, SessionID: sid, PermissionID: pid}
}

func sessStatus(sid, typ string) provider.Event {
	return provider.Event{Type: provider.SessionStatus, SessionID: sid, Raw: []byte(`{"status":{"type":"` + typ + `"}}`)}
}

// seed appends n schema-valid events straight to the log.
func (g *rig) seed(n int) {
	g.t.Helper()
	for i := 0; i < n; i++ {
		if _, err := g.st.Append(ctx, nil, events.Event{TS: "t", Type: "node.abort", SessionID: "s1", Payload: []byte(`{"session_id":"s1"}`)}); err != nil {
			g.t.Fatal(err)
		}
	}
}

func (g *rig) log() []events.Event {
	g.t.Helper()
	evs, err := g.st.Read(ctx, 0)
	if err != nil {
		g.t.Fatal(err)
	}
	return evs
}

// eventually waits (bounded) for an event of the log to satisfy ok.
func (g *rig) eventually(what string, ok func(events.Event) bool) {
	g.t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if slices.ContainsFunc(g.log(), ok) {
			return
		}
	}
	g.t.Fatalf("%s never happened; log: %+v", what, g.log())
}

type abortFails struct{ *fake.Fake }

func (abortFails) Abort(context.Context, string) error { return errors.New("boom-secret") }

type row struct {
	method, path, body string
	hdr                []string
	setup              func(*rig)
	wrap               func(*fake.Fake) provider.Provider
	status             int
	code               string // error code; "" for a 2xx
	resp               string // response schema of a 2xx with a body
	req                string // when set: the body is schema-valid exactly when the status is < 400
}

func TestStatusCodes(t *testing.T) {
	const limit = 64 << 10
	text := func(n int) string { return `{"text":"` + strings.Repeat("a", n) + `"}` } // n+11 bytes
	ct := func(v string) []string { return []string{"Content-Type", v} }
	asked1 := func(g *rig) { g.ingest(asked("per_1", "s1")) }
	closed := func(g *rig) { g.st.Close() }
	promptFails := func(g *rig) {
		g.f.OnPrompt = func(fake.Call) ([]provider.Event, error) { return nil, errors.New("boom-secret") }
	}
	sessionsFail := func(g *rig) { g.f.SessionsErr = errors.New("boom-secret") }
	once, post := `{"reply":"once"}`, "POST"
	for _, tc := range []row{
		{path: "/approvals", status: 200, resp: "ApprovalsResponse"},
		{path: "/approvals?state=pending", status: 200, resp: "ApprovalsResponse"},
		{path: "/approvals?state=all", status: 400, code: "bad_request"},
		{path: "/approvals?state=", status: 400, code: "bad_request"},
		{path: "/events?from_seq=0&limit=10", status: 200, resp: "EventsResponse"},
		{path: "/events?from_seq=abc", status: 400, code: "bad_request"},
		{path: "/events?from_seq=-1", status: 400, code: "bad_request"},
		{path: "/events?from_seq=99999999999999999999", status: 400, code: "bad_request"},
		{path: "/events?limit=abc", status: 400, code: "bad_request"},
		{path: "/events?limit=0", status: 400, code: "bad_request"},
		{path: "/events?limit=-5", status: 400, code: "bad_request"},
		{path: "/events?correlation_id=cmd-x", status: 200, resp: "EventsResponse"},
		{path: "/events?correlation_id=", status: 400, code: "bad_request"},
		{path: "/events?correlation_id=cmd-x&from_seq=abc", status: 400, code: "bad_request"},
		{path: "/events?correlation_id=cmd-x&limit=0", status: 400, code: "bad_request"},                                // (added) limit rules unchanged
		{path: "/commands/cmd-0000000000000000", status: 404, code: "unknown_command"},                                  // well formed, no rows
		{path: "/commands/x", status: 404, code: "unknown_command"},                                                     // malformed
		{path: "/commands/op-0123456789abcdef", status: 404, code: "unknown_command"},                                   // an operation id
		{path: "/commands/cmd-0000000000000000", setup: closed, status: 500, code: "internal"},                          // the store is asked
		{path: "/commands/x", setup: closed, status: 404, code: "unknown_command"},                                      // the store is not
		{path: "/commands/cmd-0000000000000000", hdr: []string{"Authorization", ""}, status: 401, code: "unauthorized"}, // the chain, on the new path
		{path: "/commands/cmd-0000000000000000", hdr: []string{"Origin", "http://evil.com"}, status: 403, code: "origin_forbidden"},
		{path: "/sessions", status: 200, resp: "SessionsResponse"},
		{path: "/sessions", setup: sessionsFail, status: 502, code: "provider_error"},
		{path: "/ws?from_seq=abc", status: 400, code: "bad_request"},
		{path: "/ws?from_seq=1", status: 400, code: "bad_request"},  // ahead of an empty log
		{path: "/ws", status: 400, code: "bad_request"},             // a plain GET offers no tsukuru.v1
		{path: "/ws", setup: closed, status: 500, code: "internal"}, // the 503 cap needs held connections: TestWSCap503
		{path: "/ws", hdr: []string{"Authorization", ""}, status: 401, code: "unauthorized"},
		{path: "/ws", hdr: []string{"Origin", "http://evil.com"}, status: 403, code: "origin_forbidden"},

		{method: post, path: "/approvals/per_1/reply", body: once, setup: asked1, status: 200, resp: "ReplyResponse", req: "ReplyRequest"},
		{method: post, path: "/approvals/per_1/reply", body: `{"reply":"reject"}`, setup: asked1, status: 200, resp: "ReplyResponse", req: "ReplyRequest"},
		{method: post, path: "/approvals/per_1/reply", body: once, hdr: ct("application/json; charset=utf-8"), setup: asked1, status: 200, resp: "ReplyResponse"},
		{method: post, path: "/approvals/per_1/reply", body: `{"reply":"always"}`, setup: asked1, status: 400, code: "bad_request", req: "ReplyRequest"},
		{method: post, path: "/approvals/per_1/reply", body: `{}`, setup: asked1, status: 400, code: "bad_request", req: "ReplyRequest"},
		{method: post, path: "/approvals/per_1/reply", body: `{"reply":"once","x":1}`, setup: asked1, status: 400, code: "bad_request", req: "ReplyRequest"},
		{method: post, path: "/approvals/per_1/reply", body: `{"reply":`, setup: asked1, status: 400, code: "bad_request"},
		{method: post, path: "/approvals/per_1/reply", body: ``, setup: asked1, status: 400, code: "bad_request"},
		{method: post, path: "/approvals/per_1/reply", body: once + ` {}`, setup: asked1, status: 400, code: "bad_request"},
		{method: post, path: "/approvals/per_1/reply", body: once, hdr: ct("text/plain"), setup: asked1, status: 415, code: "unsupported_media_type"},
		{method: post, path: "/approvals/per_1/reply", body: once, hdr: ct(""), setup: asked1, status: 415, code: "unsupported_media_type"},
		{method: post, path: "/approvals/per_1/reply", body: text(limit), setup: asked1, status: 413, code: "payload_too_large"},
		{method: post, path: "/approvals/per_x/reply", body: once, status: 404, code: "unknown_permission"},
		{method: post, path: "/approvals/per_1/reply", body: once, setup: closed, status: 500, code: "internal"},
		{path: "/approvals", setup: closed, status: 500, code: "internal"},

		{method: post, path: "/sessions/s1/prompt", body: `{"text":"hi"}`, status: 202, req: "PromptRequest"},
		{method: post, path: "/sessions/s1/prompt", body: text(limit - 11), status: 202, req: "PromptRequest"}, // exactly 64 KiB
		{method: post, path: "/sessions/s1/prompt", body: text(limit - 10), status: 413, code: "payload_too_large"},
		{method: post, path: "/sessions/s1/prompt", body: `{"text":""}`, status: 400, code: "bad_request", req: "PromptRequest"},
		{method: post, path: "/sessions/s1/prompt", body: `{}`, status: 400, code: "bad_request", req: "PromptRequest"},
		{method: post, path: "/sessions/s1/prompt", body: `{"text":5}`, status: 400, code: "bad_request", req: "PromptRequest"},
		{method: post, path: "/sessions/s1/prompt", body: `{"text":"hi","x":1}`, status: 400, code: "bad_request", req: "PromptRequest"},
		{method: post, path: "/sessions/s1/prompt", body: `{"text":"hi"}`, hdr: ct("text/plain"), status: 415, code: "unsupported_media_type"},
		{method: post, path: "/sessions/s1/prompt", body: `{"text":"hi"}`, setup: promptFails, status: 502, code: "provider_error"},
		{method: post, path: "/sessions/s1/prompt", body: `{"text":"hi"}`, setup: closed, status: 500, code: "internal"},

		{method: post, path: "/sessions/s1/abort", body: `{}`, status: 204},
		{method: post, path: "/sessions/s1/abort", body: `{}`, hdr: ct("text/plain"), status: 415, code: "unsupported_media_type"},
		{method: post, path: "/sessions/s1/abort", body: `{"x":1}`, status: 400, code: "bad_request"},
		{method: post, path: "/sessions/s1/abort", body: ``, status: 400, code: "bad_request"},
		{method: post, path: "/sessions/s1/abort", body: text(limit - 10), status: 413, code: "payload_too_large"},
		{method: post, path: "/sessions/s1/abort", body: `{}`, wrap: func(f *fake.Fake) provider.Provider { return abortFails{f} }, status: 502, code: "provider_error"},
	} {
		method := cmp.Or(tc.method, "GET")
		name := method + " " + tc.path + " " + strings.Join(tc.hdr, "=") + " " + tc.body[:min(len(tc.body), 30)]
		t.Run(name, func(t *testing.T) {
			g := newRig(t, tc.wrap)
			if tc.setup != nil {
				tc.setup(g)
			}
			rec := g.call(method, tc.path, tc.body, tc.hdr...)
			if tc.code != "" {
				g.wantErr(rec, tc.status, tc.code)
			} else {
				g.want(rec, tc.status, tc.resp)
			}
			for _, leak := range []string{"boom-secret", "database is closed"} {
				if strings.Contains(rec.Body.String(), leak) {
					t.Fatalf("error body leaks internals: %q", rec.Body)
				}
			}
			if tc.req != "" {
				if err := schematest.Valid(t, tc.req, []byte(tc.body)); (err == nil) != (tc.status < 400) {
					t.Fatalf("status %d but request schema %s says %v", tc.status, tc.req, err)
				}
			}
		})
	}
}

func TestRouting(t *testing.T) {
	g := newRig(t)
	for path, allow := range map[string]string{
		"/approvals": "GET", "/approvals/x/reply": "POST", "/sessions": "GET",
		"/events": "GET", "/sessions/x/prompt": "POST", "/sessions/x/abort": "POST", "/commands/x": "GET",
	} {
		rec := g.call("PUT", path, "")
		g.wantErr(rec, 405, "method_not_allowed")
		if got := rec.Header().Get("Allow"); got != allow {
			t.Errorf("%s: Allow %q, want %q", path, got, allow)
		}
	}
	// an unknown route answers the envelope through New, not the stdlib plain-text 404
	g.wantErr(g.call("GET", "/nope", ""), 404, "not_found")
	g.wantErr(g.call("POST", "/approvals/x/reply/extra", `{}`), 404, "not_found")
}

type approvalsBody struct {
	AsOf      int64             `json:"as_of_seq"`
	Approvals []events.Approval `json:"approvals"`
}

func (g *rig) approvals() approvalsBody {
	g.t.Helper()
	rec := g.call("GET", "/approvals", "")
	g.want(rec, 200, "ApprovalsResponse")
	var b approvalsBody
	decode(g.t, rec, &b)
	return b
}

func ids(as []events.Approval) (out []string) {
	for _, a := range as {
		out = append(out, a.PermissionID)
	}
	return out
}

type replyBody struct {
	CommandID string `json:"command_id"`
	State     string `json:"state"`
	Reason    string `json:"reason"`
}

func (g *rig) reply(pid, r string) replyBody {
	g.t.Helper()
	rec := g.call("POST", "/approvals/"+pid+"/reply", `{"reply":"`+r+`"}`)
	g.want(rec, 200, "ReplyResponse")
	var b replyBody
	decode(g.t, rec, &b)
	return b
}

func TestApprovals(t *testing.T) {
	t.Run("empty log", func(t *testing.T) {
		if b := newRig(t).approvals(); b.AsOf != 0 || len(b.Approvals) != 0 {
			t.Fatalf("%+v", b)
		}
	})
	t.Run("dedup after restart", func(t *testing.T) {
		g := newRig(t)
		g.ingest(asked("per_1", "s1"), asked("per_2", "s2"))
		g.ingest(provider.Event{Type: provider.PermissionAsked, SessionID: "s1", PermissionID: "per_1", Raw: []byte(`{"tool":"edit"}`)})
		b := g.approvals()
		if got := ids(b.Approvals); !slices.Equal(got, []string{"per_2", "per_1"}) { // by asked_seq
			t.Fatalf("approvals %v, want [per_2 per_1]", got)
		}
		if a := b.Approvals[1]; a.AskedSeq != 3 || string(a.Raw) != `{"tool":"edit"}` || a.SessionID != "s1" || a.CommandID != "" {
			t.Fatalf("newest asked must win: %+v", a)
		}
		if b.AsOf != 3 {
			t.Fatalf("as_of_seq %d, want the log head 3", b.AsOf)
		}
	})
	t.Run("resolved excluded", func(t *testing.T) {
		g := newRig(t)
		g.ingest(asked("per_1", "s1"), asked("per_2", "s1"), replied("per_1", "s1"))
		if b := g.approvals(); !slices.Equal(ids(b.Approvals), []string{"per_2"}) || b.AsOf != 3 {
			t.Fatalf("%+v", b)
		}
	})
	t.Run("failed command stays listed for retry", func(t *testing.T) {
		g := newRig(t)
		g.f.OnReply = func(fake.Call) ([]provider.Event, error) { return nil, errors.New("boom") }
		g.ingest(asked("per_1", "s1"), asked("per_2", "s1"))
		if r := g.reply("per_1", "once"); r.State != "FAILED" {
			t.Fatalf("reply %+v, want 200 FAILED", r)
		}
		if b := g.approvals(); !slices.Equal(ids(b.Approvals), []string{"per_1", "per_2"}) || b.Approvals[0].CommandState != "FAILED" {
			t.Fatalf("a FAILED command must keep its approval retryable: %+v", b.Approvals)
		}
	})
	t.Run("open command shown with its state", func(t *testing.T) {
		g := newRig(t)
		g.ingest(asked("per_1", "s1"))
		r := g.reply("per_1", "once")
		b := g.approvals()
		if len(b.Approvals) != 1 || b.Approvals[0].CommandID != r.CommandID || b.Approvals[0].CommandState != "ACKNOWLEDGED" {
			t.Fatalf("%+v vs reply %+v", b.Approvals, r)
		}
	})
}

func TestReplyBody(t *testing.T) {
	t.Run("state at response time", func(t *testing.T) {
		g := newRig(t)
		g.ingest(asked("per_1", "s1"))
		r := g.reply("per_1", "once")
		if r.State != "ACKNOWLEDGED" || r.Reason != "" || !strings.HasPrefix(r.CommandID, "cmd-") {
			t.Fatalf("%+v: the winner answers at response time, SUCCEEDED comes later over the stream", r)
		}
		last := g.log()[len(g.log())-1]
		if last.CorrelationID != r.CommandID || !strings.Contains(string(last.Payload), `"ACKNOWLEDGED"`) {
			t.Fatalf("the response must be the latest transition of its command: %+v", last)
		}
		want := []fake.Call{{Method: "ReplyPermission", SessionID: "s1", PermissionID: "per_1", Reply: provider.Once}}
		if !slices.Equal(g.f.Calls, want) {
			t.Fatalf("calls %+v, want %+v", g.f.Calls, want)
		}
	})
	t.Run("reject passes through", func(t *testing.T) {
		g := newRig(t)
		g.ingest(asked("per_7", "s9"))
		g.reply("per_7", "reject")
		if c := g.f.Calls; len(c) != 1 || c[0].Reply != provider.Reject || c[0].SessionID != "s9" || c[0].PermissionID != "per_7" {
			t.Fatalf("calls %+v", c)
		}
	})
	t.Run("already resolved is data", func(t *testing.T) {
		g := newRig(t)
		g.ingest(asked("per_1", "s1"))
		first := g.reply("per_1", "once")
		second := g.reply("per_1", "once")
		if second.State != "REJECTED" || second.Reason != "already_resolved" || second.CommandID == first.CommandID {
			t.Fatalf("first %+v second %+v", first, second)
		}
		if len(g.f.Calls) != 1 {
			t.Fatalf("the loser must not reach the provider: %+v", g.f.Calls)
		}
	})
	t.Run("provider failure is data", func(t *testing.T) {
		g := newRig(t)
		g.f.OnReply = func(fake.Call) ([]provider.Event, error) { return nil, errors.New("boom") }
		g.ingest(asked("per_1", "s1"))
		if r := g.reply("per_1", "once"); r.State != "FAILED" || r.Reason != "" {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("unknown permission", func(t *testing.T) {
		g := newRig(t)
		g.ingest(asked("per_1", "s1"))
		rec := g.call("POST", "/approvals/per_x/reply", `{"reply":"once"}`)
		g.wantErr(rec, 404, "unknown_permission")
		if len(g.f.Calls) != 0 || len(g.log()) != 1 {
			t.Fatalf("a 404 must create no command and reach no provider: calls %+v log %d", g.f.Calls, len(g.log()))
		}
	})
}

type eventsBody struct {
	Events []events.Event `json:"events"`
	AsOf   int64          `json:"as_of_seq"`
}

func (g *rig) page(query string) (b eventsBody) {
	g.t.Helper()
	rec := g.call("GET", "/events?"+query, "")
	g.want(rec, 200, "EventsResponse")
	decode(g.t, rec, &b)
	return b
}

func seqs(evs []events.Event) (out []int64) {
	for _, e := range evs {
		out = append(out, e.Seq)
	}
	return out
}

func rng(lo, hi int64) (out []int64) {
	for i := lo; i <= hi; i++ {
		out = append(out, i)
	}
	return out
}

func TestEventsAsOfSeq(t *testing.T) {
	g := newRig(t)
	g.seed(5)
	for _, tc := range []struct {
		q    string
		want []int64
	}{
		{"from_seq=1&limit=2", rng(2, 3)},
		{"from_seq=3&limit=2", rng(4, 5)},
		{"", rng(1, 5)},
		{"from_seq=2", rng(3, 5)},
		{"from_seq=5", nil}, // past the end
		{"from_seq=99", nil},
		{"limit=1", rng(1, 1)},
	} {
		b := g.page(tc.q)
		if !slices.Equal(seqs(b.Events), tc.want) || b.AsOf != 5 {
			t.Errorf("?%s: seqs %v as_of %d, want %v as_of 5", tc.q, seqs(b.Events), b.AsOf, tc.want)
		}
	}
	t.Run("default and cap", func(t *testing.T) {
		g := newRig(t)
		g.seed(1200)
		for _, tc := range []struct {
			q        string
			first, n int64
		}{
			{"", 1, 500}, {"limit=1000", 1, 1000}, {"limit=5000", 1, 1000}, {"limit=7&from_seq=1195", 1196, 5}, {"limit=7&from_seq=100", 101, 7},
		} {
			b := g.page(tc.q)
			if !slices.Equal(seqs(b.Events), rng(tc.first, tc.first+tc.n-1)) || b.AsOf != 1200 {
				t.Errorf("?%s: %d events from %v as_of %d, want %d from %d", tc.q, len(b.Events), seqs(b.Events)[:1], b.AsOf, tc.n, tc.first)
			}
		}
	})
}

// as_of_seq is read AFTER the page, so a page never holds a seq above it, even while a
// writer appends between the two queries (statistical: the reader spins at the tail).
func TestEventsAsOfSeqUnderAppends(t *testing.T) {
	g := newRig(t)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 1500; i++ {
			if _, err := g.st.Append(ctx, nil, events.Event{TS: "t", Type: "node.abort", SessionID: "s1", Payload: []byte(`{"session_id":"s1"}`)}); err != nil {
				t.Error(err)
				return
			}
		}
	}()
	for from := int64(0); ; {
		rec := g.call("GET", "/events?limit=3&from_seq="+strconv.FormatInt(from, 10), "")
		if rec.Code != 200 {
			t.Fatalf("status %d", rec.Code)
		}
		var b eventsBody
		decode(t, rec, &b)
		if len(b.Events) == 0 {
			select {
			case <-done:
				return
			default:
				continue
			}
		}
		if last := b.Events[len(b.Events)-1].Seq; b.AsOf < last {
			t.Fatalf("as_of_seq %d is below the last returned seq %d", b.AsOf, last)
		} else {
			from = last
		}
	}
}

// seedCorr appends n schema-valid events, the i-th (1-based) carrying the correlation id corr(i).
func (g *rig) seedCorr(n int, corr func(i int) string) {
	g.t.Helper()
	for i := 1; i <= n; i++ {
		e := events.Event{TS: "t", Type: "node.abort", SessionID: "s1", CorrelationID: corr(i), Payload: []byte(`{"session_id":"s1"}`)}
		if _, err := g.st.Append(ctx, nil, e); err != nil {
			g.t.Fatal(err)
		}
	}
}

func TestEventsByCorrelation(t *testing.T) {
	// get validates the 200 body as an EventsResponse and checks the token never appears
	get := func(g *rig, q string) (b eventsBody, raw string) {
		t.Helper()
		rec := g.call("GET", "/events?"+q, "")
		g.want(rec, 200, "EventsResponse")
		decode(t, rec, &b)
		if strings.Contains(rec.Body.String(), tok) {
			t.Fatalf("the body carries the token: %q", rec.Body)
		}
		return b, rec.Body.String()
	}
	of := func(g *rig, corr string) (out []int64) { // the seqs of the log rows of one correlation id
		for _, e := range g.log() {
			if e.CorrelationID == corr {
				out = append(out, e.Seq)
			}
		}
		return out
	}
	t.Run("command id", func(t *testing.T) {
		g := newRig(t)
		g.ingest(asked("per_1", "s1"), asked("per_2", "s1"))
		c1 := g.reply("per_1", "once").CommandID
		g.ingest(sessStatus("s1", "busy"), replied("per_1", "s1")) // interleaved, one of them the SUCCEEDED trigger
		c2 := g.reply("per_2", "once").CommandID
		g.ingest(replied("per_2", "s1"))
		want, log := of(g, c1), g.log()
		b, _ := get(g, "correlation_id="+c1)
		if head := log[len(log)-1].Seq; len(want) < 2 || len(want) >= len(log) || !slices.Equal(seqs(b.Events), want) || b.AsOf != head || b.AsOf <= want[len(want)-1] {
			t.Fatalf("seqs %v as_of %d, want %v as_of the log head (not the last returned seq)", seqs(b.Events), b.AsOf, want)
		}
		for _, e := range b.Events {
			if e.CorrelationID != c1 || e.Type != "command.transitioned" {
				t.Fatalf("a row of another correlation leaked: %+v", e)
			}
		}
		if b2, _ := get(g, "correlation_id="+c2); !slices.Equal(seqs(b2.Events), of(g, c2)) {
			t.Fatalf("second command: seqs %v, want %v", seqs(b2.Events), of(g, c2))
		}
	})
	t.Run("op id", func(t *testing.T) {
		g := newRig(t)
		g.want(g.call("POST", "/sessions/s1/prompt", `{"text":"ok"}`), 202, "")
		g.f.OnPrompt = func(fake.Call) ([]provider.Event, error) { return nil, errors.New("boom") }
		g.wantErr(g.call("POST", "/sessions/s2/prompt", `{"text":"x"}`), 502, "provider_error")
		op := g.log()[1].CorrelationID // the failed prompt's node.prompt; its node.error shares the id
		b, _ := get(g, "correlation_id="+op)
		if len(b.Events) != 2 || b.Events[0].Type != "node.prompt" || b.Events[1].Type != "node.error" || !slices.Equal(seqs(b.Events), []int64{2, 3}) || b.AsOf != 3 {
			t.Fatalf("%+v as_of %d, want node.prompt then node.error", b.Events, b.AsOf)
		}
	})
	t.Run("from_seq and limit", func(t *testing.T) {
		g := newRig(t)
		g.seedCorr(9, func(i int) string {
			if slices.Contains([]int{3, 5, 8, 9}, i) {
				return "cmd-c"
			}
			return ""
		})
		for q, want := range map[string][]int64{
			"from_seq=3&limit=2": {5, 8}, // from_seq exclusive, the filter before the page
			"limit=3":            {3, 5, 8},
			"from_seq=9":         nil,
		} {
			if b, _ := get(g, "correlation_id=cmd-c&"+q); !slices.Equal(seqs(b.Events), want) || b.AsOf != 9 {
				t.Errorf("?%s: seqs %v as_of %d, want %v as_of 9", q, seqs(b.Events), b.AsOf, want)
			}
		}
	})
	t.Run("default and cap", func(t *testing.T) {
		g := newRig(t)
		g.seedCorr(1001, func(int) string { return "cmd-big" })
		for q, n := range map[string]int{"": 500, "&limit=5000": 1000, "&limit=1000": 1000, "&limit=1": 1} {
			if b, _ := get(g, "correlation_id=cmd-big"+q); len(b.Events) != n || b.AsOf != 1001 {
				t.Errorf("?%s: %d events as_of %d, want %d as_of 1001", q, len(b.Events), b.AsOf, n)
			}
		}
	})
	t.Run("unknown id is an empty page", func(t *testing.T) {
		g := newRig(t)
		g.seed(3)
		for _, id := range []string{"cmd-0000000000000000", "op-0000000000000000", "x"} {
			if b, raw := get(g, "correlation_id="+id); len(b.Events) != 0 || b.AsOf != 3 || !strings.Contains(raw, `"events":[]`) {
				t.Errorf("%s: %s, want 200 with an empty non-null events array and as_of_seq 3", id, raw)
			}
		}
	})
}

type traceBody struct {
	Command  commands.View  `json:"command"`
	Events   []events.Event `json:"events"`
	CausedBy []events.Event `json:"caused_by"`
}

// trace reads a command's trace: the 200 body must validate as a CommandTrace and never carry the token.
func (g *rig) trace(id string) (b traceBody, raw string) {
	g.t.Helper()
	rec := g.call("GET", "/commands/"+id, "")
	g.want(rec, 200, "CommandTrace")
	decode(g.t, rec, &b)
	if strings.Contains(rec.Body.String(), tok) {
		g.t.Fatalf("the body carries the token: %q", rec.Body)
	}
	return b, rec.Body.String()
}

// viewKeys is the set of keys of the raw "command" object, to tell an absent key from a zero one.
func viewKeys(t *testing.T, raw string) map[string]json.RawMessage {
	t.Helper()
	var x struct{ Command map[string]json.RawMessage }
	if err := json.Unmarshal([]byte(raw), &x); err != nil {
		t.Fatal(err)
	}
	return x.Command
}

// traceWant is what the log itself says about a command: its own rows, and the distinct rows they
// cite that are not their own, both by seq.
func (g *rig) traceWant(id string) (own, causes []int64) {
	g.t.Helper()
	log, isOwn := g.log(), map[int64]bool{}
	for _, e := range log {
		if e.Type == "command.transitioned" && e.CorrelationID == id {
			own, isOwn[e.Seq] = append(own, e.Seq), true
		}
	}
	for _, e := range log {
		if c := e.CausationID; isOwn[e.Seq] && c != 0 && !isOwn[c] && !slices.Contains(causes, c) {
			causes = append(causes, c)
		}
	}
	slices.Sort(causes)
	return own, causes
}

func TestCommandTrace(t *testing.T) {
	t.Run("traced end to end", func(t *testing.T) {
		g := newRig(t)
		g.ingest(asked("per_1", "s1"))
		id := g.reply("per_1", "once").CommandID
		g.ingest(replied("per_1", "s1"), sessStatus("s1", "idle")) // EXECUTING, then SUCCEEDED
		own, causes := g.traceWant(id)
		b, raw := g.trace(id)
		if len(own) != 6 || len(causes) != 3 || causes[0] != 1 || !slices.Equal(seqs(b.Events), own) || !slices.Equal(seqs(b.CausedBy), causes) {
			t.Fatalf("events %v caused_by %v, want the log's own rows %v and causes %v (asked row first)", seqs(b.Events), seqs(b.CausedBy), own, causes)
		}
		if c := b.Command; c.CommandID != id || c.Kind != "reply_permission" || c.SessionID != "s1" || c.PermissionID != "per_1" || c.Reply != provider.Once || c.State != commands.Succeeded || c.CompletedAt == "" {
			t.Fatalf("command %+v", c)
		}
		if k := viewKeys(t, raw); k["error"] != nil {
			t.Fatalf("a SUCCEEDED command has no error: %s", raw)
		}
	})
	t.Run("shared cause once", func(t *testing.T) {
		g := newRig(t)
		g.ingest(asked("per_1", "s1"))
		id := g.reply("per_1", "once").CommandID
		g.ingest(sessStatus("s1", "idle")) // from ACKNOWLEDGED: EXECUTING and SUCCEEDED both cite this one row
		idle := g.log()[len(g.log())-3].Seq
		b, _ := g.trace(id)
		n := 0
		for _, e := range b.Events {
			if e.CausationID == idle {
				n++
			}
		}
		if got := seqs(b.CausedBy); n != 2 || !slices.Equal(got, []int64{1, idle}) {
			t.Fatalf("%d own rows cite seq %d; caused_by %v, want [1 %d] (once each)", n, idle, got, idle)
		}
	})
	t.Run("abort cause", func(t *testing.T) {
		g := newRig(t)
		g.ingest(asked("per_1", "s1"))
		id := g.reply("per_1", "once").CommandID
		g.want(g.call("POST", "/sessions/s1/abort", `{}`), 204, "")
		b, raw := g.trace(id)
		last := b.Events[len(b.Events)-1]
		var ab *events.Event
		for i, e := range b.CausedBy {
			if e.Type == "node.abort" {
				ab = &b.CausedBy[i]
			}
		}
		if ab == nil || ab.Seq != last.CausationID || b.Command.State != commands.Cancelled || b.Command.Reason != "aborted" || b.Command.CompletedAt == "" || viewKeys(t, raw)["error"] != nil {
			t.Fatalf("caused_by %+v, want the node.abort row the CANCELLED row cites; command %+v", b.CausedBy, b.Command)
		}
	})
	t.Run("open command has no completed_at or error", func(t *testing.T) {
		g := newRig(t)
		g.ingest(asked("per_1", "s1"))
		id := g.reply("per_1", "once").CommandID
		b, raw := g.trace(id)
		k := viewKeys(t, raw)
		if b.Command.State != commands.Acknowledged || k["completed_at"] != nil || k["error"] != nil || k["updated_at"] == nil {
			t.Fatalf("an open command shows neither completed_at nor error: %s", raw)
		}
	})
	t.Run("FAILED has error", func(t *testing.T) {
		g := newRig(t)
		g.f.OnReply = func(fake.Call) ([]provider.Event, error) { return nil, errors.New("boom") }
		g.ingest(asked("per_1", "s1"))
		id := g.reply("per_1", "once").CommandID
		b, raw := g.trace(id)
		if e := b.Command.Error; b.Command.State != commands.Failed || e == nil || e.Code != "provider_error" || e.Message != "boom" || b.Command.CompletedAt != b.Events[len(b.Events)-1].TS {
			t.Fatalf("a FAILED command shows its error and completed_at: %s", raw)
		}
	})
	t.Run("REJECTED has no error", func(t *testing.T) {
		g := newRig(t)
		g.ingest(asked("per_1", "s1"))
		g.reply("per_1", "once")
		id := g.reply("per_1", "once").CommandID // the loser
		b, raw := g.trace(id)
		if c := b.Command; c.State != commands.Rejected || c.Reason != "already_resolved" || c.CompletedAt == "" || viewKeys(t, raw)["error"] != nil {
			t.Fatalf("a REJECTED command has a reason and completed_at but no error: %s", raw)
		}
	})
	t.Run("an unreadable row is a 500 without detail", func(t *testing.T) {
		g := newRig(t)
		if _, err := g.st.Append(ctx, nil, events.Event{TS: "t", Type: "command.transitioned", SessionID: "s1", CorrelationID: "cmd-0b", Payload: []byte(`[1]`)}); err != nil {
			t.Fatal(err)
		}
		g.wantErr(g.call("GET", "/commands/cmd-0b", ""), 500, "internal")
	})
	t.Run("pre-ledger command has an empty caused_by, not null", func(t *testing.T) {
		g := newRig(t)
		for _, st := range []string{"REQUESTED", "ACCEPTED"} { // rows without causation, as before the ledger
			p := `{"command_id":"cmd-0a","kind":"reply_permission","state":"` + st + `","permission_id":"per_1"}`
			if _, err := g.st.Append(ctx, nil, events.Event{TS: "t", Type: "command.transitioned", SessionID: "s1", CorrelationID: "cmd-0a", Payload: []byte(p)}); err != nil {
				t.Fatal(err)
			}
		}
		b, raw := g.trace("cmd-0a")
		if len(b.Events) != 2 || !strings.Contains(raw, `"caused_by":[]`) || b.Command.State != commands.Accepted {
			t.Fatalf("want 2 events and \"caused_by\":[], got %s", raw)
		}
	})
}

func TestCommandTrace404(t *testing.T) {
	const unknown = "cmd-0000000000000000"
	// none of these matches ^cmd-[0-9a-f]+$ (the %0A one only through a loose $)
	malformed := []string{"x", "cmd-zz", "CMD-1", "cmd-", "cmd-0A", "cmd-0a%0A", "cmd-0a%2Fb", "xcmd-0a", "op-0123456789abcdef"}
	t.Run("byte identical", func(t *testing.T) {
		g := newRig(t)
		g.want(g.call("POST", "/sessions/s1/prompt", `{"text":"ok"}`), 202, "")
		op := g.log()[0].CorrelationID // a real operation id: its node.prompt row exists
		first := g.call("GET", "/commands/"+unknown, "")
		g.wantErr(first, 404, "unknown_command")
		for _, id := range append([]string{op}, malformed...) {
			rec := g.call("GET", "/commands/"+id, "")
			g.wantErr(rec, 404, "unknown_command")
			if rec.Body.String() != first.Body.String() {
				t.Errorf("%s: body %q differs from the unknown id's %q", id, rec.Body, first.Body)
			}
		}
	})
	t.Run("a malformed id never reaches the store", func(t *testing.T) {
		g := newRig(t)
		g.st.Close() // a store read now answers 500
		for _, id := range malformed {
			g.wantErr(g.call("GET", "/commands/"+id, ""), 404, "unknown_command")
		}
		g.wantErr(g.call("GET", "/commands/"+unknown, ""), 500, "internal") // well-formed: the store is asked
	})
	t.Run("multi-segment and dot-segment paths are the router's", func(t *testing.T) {
		g := newRig(t)
		for _, p := range []string{"/commands/..", "/commands/a/b", "/commands/"} {
			g.wantErr(g.call("GET", p, ""), 404, "not_found")
		}
	})
}

// the trace schemas reject what the node must never produce
func TestCommandTraceSchema(t *testing.T) {
	const ev = `{"seq":1,"ts":"t","type":"command.transitioned","session_id":"s1","correlation_id":"cmd-a","payload":{"command_id":"cmd-a","kind":"reply_permission","state":"REQUESTED","permission_id":"p"}}`
	const abort = `{"seq":2,"ts":"t","type":"node.abort","payload":{"session_id":"s1"}}`
	view := func(extra string) string {
		return `{"command_id":"cmd-a","kind":"reply_permission","session_id":"s1","permission_id":"p","created_at":"t","updated_at":"t"` + extra + `}`
	}
	doc := func(cmd, evs, by string) string {
		return `{"command":` + cmd + `,"events":[` + evs + `],"caused_by":[` + by + `]}`
	}
	open, failed := `,"state":"ACKNOWLEDGED"`, `,"state":"FAILED"`
	for _, tc := range []struct {
		name, body string
		ok         bool
	}{
		{"open command", doc(view(open), ev, abort), true},
		{"succeeded", doc(view(`,"state":"SUCCEEDED","completed_at":"t","reply":"once"`), ev, ""), true},
		{"failed with its error", doc(view(failed+`,"completed_at":"t","error":{"code":"provider_error","message":"m"}`), ev, ""), true},
		{"failed without error", doc(view(failed+`,"completed_at":"t"`), ev, ""), false},
		{"empty error message", doc(view(failed+`,"error":{"code":"c","message":""}`), ev, ""), false},
		{"bad reply", doc(view(open+`,"reply":"always"`), ev, ""), false},
		{"unknown state", doc(view(`,"state":"DONE"`), ev, ""), false},
		{"another kind", doc(strings.Replace(view(open), "reply_permission", "other", 1), ev, ""), false},
		{"unknown key", doc(view(open+`,"x":1`), ev, ""), false},
		{"empty completed_at", doc(view(open+`,"completed_at":""`), ev, ""), false},
		{"no events", doc(view(open), "", ""), false},
		{"events hold a foreign type", doc(view(open), abort, ""), false},
		{"caused_by is not an event", doc(view(open), ev, `{"seq":3}`), false},
		{"no caused_by", `{"command":` + view(open) + `,"events":[` + ev + `]}`, false},
		{"unknown key on the trace", `{"command":` + view(open) + `,"events":[` + ev + `],"caused_by":[],"x":1}`, false},
	} {
		if err := schematest.Valid(t, "CommandTrace", []byte(tc.body)); (err == nil) != tc.ok {
			t.Errorf("%s: valid=%v, want %v (%v)", tc.name, err == nil, tc.ok, err)
		}
	}
	for _, k := range []string{"command_id", "kind", "session_id", "permission_id", "state", "created_at", "updated_at"} {
		var m map[string]any
		json.Unmarshal([]byte(view(open)), &m)
		delete(m, k)
		b, _ := json.Marshal(m)
		if schematest.Valid(t, "CommandTrace", []byte(doc(string(b), ev, ""))) == nil {
			t.Errorf("a command without %s is valid", k)
		}
	}
}

type sessionsBody struct {
	AsOf     int64 `json:"as_of_seq"`
	Sessions []struct {
		provider.Session
		Status string `json:"status"`
	} `json:"sessions"`
}

func TestSessionsList(t *testing.T) {
	g := newRig(t)
	g.f.AddSession(provider.Session{ID: "s1", ProjectID: "prj", Directory: "/a", Title: "one", Updated: 11})
	g.f.AddSession(provider.Session{ID: "s2", ProjectID: "prj", Directory: "/b", Title: "two", Updated: 22})
	g.f.AddSession(provider.Session{ID: "s3", ProjectID: "prj", Directory: "/c", Title: "three", Updated: 33})
	g.f.AddSession(provider.Session{ID: "s4", ProjectID: "prj", Directory: "/d", Title: "four", Updated: 44})
	g.ingest(sessStatus("s1", "busy"), sessStatus("s2", "busy"), sessStatus("s2", "idle"), sessStatus("s4", "retry"), sessStatus("sX", "busy"))
	rec := g.call("GET", "/sessions", "")
	g.want(rec, 200, "SessionsResponse")
	var b sessionsBody
	decode(t, rec, &b)
	type pair struct{ id, status string }
	var got []pair
	for _, s := range b.Sessions {
		got = append(got, pair{s.ID, s.Status})
	}
	want := []pair{{"s1", "busy"}, {"s2", "idle"}, {"s3", "unknown"}, {"s4", "unknown"}} // latest wins; none and retry are unknown; sX is not listed
	if !slices.Equal(got, want) || b.AsOf != 5 {
		t.Fatalf("sessions %v as_of %d, want %v as_of 5", got, b.AsOf, want)
	}
	if s := b.Sessions[1]; s.ProjectID != "prj" || s.Directory != "/b" || s.Title != "two" || s.Updated != 22 {
		t.Fatalf("session fields not passed through: %+v", s)
	}
	t.Run("none", func(t *testing.T) {
		g := newRig(t)
		g.want(g.call("GET", "/sessions", ""), 200, "SessionsResponse") // an array, never null
	})
}

func TestSessionsProviderDown(t *testing.T) {
	g := newRig(t)
	g.f.SessionsErr = errors.New("boom-secret")
	g.wantErr(g.call("GET", "/sessions", ""), 502, "provider_error")
	g.f.SessionsErr = nil
	g.want(g.call("GET", "/sessions", ""), 200, "SessionsResponse")
}

func TestPromptRecorded(t *testing.T) {
	g := newRig(t)
	text := "say \"hi\"\n\tünï ✓"
	b, _ := json.Marshal(map[string]string{"text": text})
	g.want(g.call("POST", "/sessions/s1/prompt", string(b)), 202, "")
	if want := []fake.Call{{Method: "SendPrompt", SessionID: "s1", Text: text}}; !slices.Equal(g.f.Calls, want) {
		t.Fatalf("calls %+v, want %+v", g.f.Calls, want)
	}
	evs := g.log()
	var p struct{ Session_id, Text string }
	if len(evs) != 1 || evs[0].Type != "node.prompt" || json.Unmarshal(evs[0].Payload, &p) != nil || p.Text != text || p.Session_id != "s1" {
		t.Fatalf("log %+v", evs)
	}
	opID := regexp.MustCompile(`^op-[0-9a-f]{16}$`)
	if wire := g.page("from_seq=0").Events; len(wire) != 1 || !opID.MatchString(wire[0].CorrelationID) || wire[0].CausationID != 0 {
		t.Fatalf("/events shows %+v, want node.prompt with an op- correlation_id and no causation_id", wire)
	}
	g.f.OnPrompt = func(fake.Call) ([]provider.Event, error) { return nil, errors.New("boom") }
	g.wantErr(g.call("POST", "/sessions/s2/prompt", `{"text":"x"}`), 502, "provider_error")
	evs = g.log()
	if len(evs) != 3 || evs[2].Type != "node.error" || !strings.Contains(string(evs[2].Payload), `"op":"prompt"`) {
		t.Fatalf("a failed prompt must record node.error: %+v", evs)
	}
	wire := g.page("from_seq=0").Events // the failed prompt's node.prompt and its node.error share one op id
	if len(wire) != 3 || !opID.MatchString(wire[1].CorrelationID) || wire[2].CorrelationID != wire[1].CorrelationID ||
		wire[2].CausationID != wire[1].Seq || wire[1].CorrelationID == wire[0].CorrelationID {
		t.Fatalf("/events shows %+v, want node.error sharing the failed prompt's op id and citing it", wire)
	}
}

func TestAbort(t *testing.T) {
	t.Run("open command", func(t *testing.T) {
		g := newRig(t)
		g.ingest(asked("per_1", "s1"))
		r := g.reply("per_1", "once")
		g.want(g.call("POST", "/sessions/s2/abort", `{}`), 204, "") // another session: s1's command stays open
		if st, _ := g.st.LatestState(ctx, r.CommandID); st != "ACKNOWLEDGED" {
			t.Fatalf("aborting s2 touched s1's command: %s", st)
		}
		g.want(g.call("POST", "/sessions/s1/abort", `{}`), 204, "")
		if st, _ := g.st.LatestState(ctx, r.CommandID); st != "CANCELLED" {
			t.Fatalf("command state %s, want CANCELLED", st)
		}
		evs := g.log()
		n := len(evs) // abort s2: node.abort; abort s1: node.abort, then CANCELLED citing it
		if evs[n-3].Type != "node.abort" || evs[n-3].SessionID != "s2" || evs[n-2].Type != "node.abort" || evs[n-2].SessionID != "s1" || evs[n-1].Type != "command.transitioned" || evs[n-1].CausationID != evs[n-2].Seq {
			t.Fatalf("log tail %+v", evs[n-3:])
		}
		// each node.abort has its own op id and no cause; the CANCELLED row keeps the command id
		if op := regexp.MustCompile(`^op-[0-9a-f]{16}$`); !op.MatchString(evs[n-3].CorrelationID) || !op.MatchString(evs[n-2].CorrelationID) ||
			evs[n-3].CorrelationID == evs[n-2].CorrelationID || evs[n-3].CausationID != 0 || evs[n-2].CausationID != 0 || evs[n-1].CorrelationID != r.CommandID {
			t.Fatalf("ids on the log tail %+v", evs[n-3:])
		}
		calls := g.f.Calls
		if len(calls) != 3 || calls[1] != (fake.Call{Method: "Abort", SessionID: "s2"}) || calls[2] != (fake.Call{Method: "Abort", SessionID: "s1"}) {
			t.Fatalf("calls %+v", calls)
		}
	})
	t.Run("idle session still reaches the provider", func(t *testing.T) {
		g := newRig(t)
		g.want(g.call("POST", "/sessions/s9/abort", `{}`), 204, "")
		if c := g.f.Calls; len(c) != 1 || c[0] != (fake.Call{Method: "Abort", SessionID: "s9"}) {
			t.Fatalf("calls %+v", c)
		}
	})
	t.Run("provider failure", func(t *testing.T) {
		g := newRig(t, func(f *fake.Fake) provider.Provider { return abortFails{f} })
		g.wantErr(g.call("POST", "/sessions/s1/abort", `{}`), 502, "provider_error")
		if evs := g.log(); len(evs) != 2 || evs[1].Type != "node.error" || !strings.Contains(string(evs[1].Payload), `"op":"abort"`) {
			t.Fatalf("log %+v", evs)
		}
		wire := g.page("from_seq=0").Events // the node.error shares the node.abort's op id and cites it
		if len(wire) != 2 || !regexp.MustCompile(`^op-[0-9a-f]{16}$`).MatchString(wire[0].CorrelationID) ||
			wire[1].CorrelationID != wire[0].CorrelationID || wire[1].CausationID != wire[0].Seq {
			t.Fatalf("/events shows %+v, want node.error sharing the node.abort's op id and citing it", wire)
		}
	})
}

// gated holds a provider call until release (or the call's own ctx ends); prompt and abort then fail.
type gated struct {
	*fake.Fake
	entered chan struct{} // buffered: one signal per blocked call
	release chan struct{}
}

func (g *gated) wait(c context.Context) error {
	g.entered <- struct{}{}
	select {
	case <-g.release:
		return nil
	case <-c.Done():
		return c.Err()
	}
}

func (g *gated) ReplyPermission(c context.Context, sid, pid string, r provider.Reply) error {
	if err := g.wait(c); err != nil {
		return err
	}
	return g.Fake.ReplyPermission(c, sid, pid, r)
}

func (g *gated) SendPrompt(c context.Context, _, _ string) error {
	if err := g.wait(c); err != nil {
		return err
	}
	return errors.New("boom")
}

func (g *gated) Abort(c context.Context, _ string) error {
	if err := g.wait(c); err != nil {
		return err
	}
	return errors.New("boom")
}

func newGated(t *testing.T) (*rig, *gated) {
	var gp *gated
	g := newRig(t, func(f *fake.Fake) provider.Provider {
		gp = &gated{Fake: f, entered: make(chan struct{}, 1), release: make(chan struct{})}
		return gp
	})
	return g, gp
}

// live serves the rig on a real listener and hands out the request context the handler saw.
func (g *rig) live() (url string, ctxs <-chan context.Context) {
	ts := httptest.NewUnstartedServer(nil)
	c := cfg()
	c.Port = ts.Listener.Addr().(*net.TCPAddr).Port
	api := New(c, g.svc, g.st, g.p)
	ch := make(chan context.Context, 1)
	ts.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ch <- r.Context()
		api.ServeHTTP(w, r)
	})
	ts.Start()
	g.t.Cleanup(ts.Close)
	return ts.URL, ch
}

// A client that disconnects mid-call must not strand the work: the provider call and the
// store writes that follow it run on a context detached from the request.
func TestClientVanishes(t *testing.T) {
	for _, tc := range []struct {
		op, path, body, what string
		done                 func(events.Event) bool
	}{
		{"reply", "/approvals/per_1/reply", `{"reply":"once"}`, "command SUCCEEDED", func(e events.Event) bool {
			return e.Type == "command.transitioned" && strings.Contains(string(e.Payload), `"SUCCEEDED"`)
		}},
		{"prompt", "/sessions/s1/prompt", `{"text":"hi"}`, "node.error for the failed prompt", func(e events.Event) bool {
			return e.Type == "node.error" && strings.Contains(string(e.Payload), `"op":"prompt"`)
		}},
		{"abort", "/sessions/s1/abort", `{}`, "node.error for the failed abort", func(e events.Event) bool {
			return e.Type == "node.error" && strings.Contains(string(e.Payload), `"op":"abort"`)
		}},
	} {
		t.Run(tc.op, func(t *testing.T) {
			g, gp := newGated(t)
			g.ingest(asked("per_1", "s1"))
			rctx, stop := context.WithCancel(ctx)
			t.Cleanup(stop)
			ch, _ := gp.Connect(rctx)
			go g.svc.Run(rctx, ch)
			url, ctxs := g.live()
			cctx, cancel := context.WithCancel(ctx)
			req, _ := http.NewRequestWithContext(cctx, "POST", url+"/api/v1"+tc.path, strings.NewReader(tc.body))
			req.Header.Set("Authorization", "Bearer "+tok)
			req.Header.Set("Content-Type", "application/json")
			gone := make(chan error, 1)
			go func() {
				resp, err := http.DefaultClient.Do(req)
				if err == nil {
					resp.Body.Close()
				}
				gone <- err
			}()
			rc := <-ctxs
			<-gp.entered // the provider call is in flight
			cancel()
			if err := <-gone; !errors.Is(err, context.Canceled) {
				t.Fatalf("client error %v", err)
			}
			select {
			case <-rc.Done():
			case <-time.After(5 * time.Second):
				t.Fatal("the server never saw the disconnect, so this test proves nothing")
			}
			close(gp.release)
			g.eventually(tc.what, tc.done)
		})
	}
}

// A path that is not already clean would be redirected by ServeMux (307, text/html): it
// answers the 404 envelope instead, after auth like every other route.
func TestNonCanonicalPath(t *testing.T) {
	g := newRig(t)
	send := func(method, path, token string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, base+"/api/v1/approvals", strings.NewReader("{}"))
		r.URL.Path = path
		r.Header.Set("Content-Type", "application/json")
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		g.srv.ServeHTTP(rec, r)
		return rec
	}
	for _, p := range []string{"//api/v1/approvals", "/api/v1//approvals", "/api/v1/./approvals", "/x/../api/v1/approvals", "/api/v1/../api/v1/approvals"} {
		for _, m := range []string{"GET", "POST"} {
			if rec := send(m, p, tok); rec.Code != 404 || !strings.Contains(rec.Body.String(), `"not_found"`) {
				t.Errorf("%s %s: %d %q, want the 404 not_found envelope", m, p, rec.Code, rec.Body)
			}
		}
		if rec := send("GET", p, ""); rec.Code != 401 { // nothing is answered before auth
			t.Errorf("%s without a token: %d, want 401", p, rec.Code)
		}
	}
	if rec := send("GET", "/api/v1/approvals", tok); rec.Code != 200 { // the canonical form still routes
		t.Fatalf("canonical path: %d", rec.Code)
	}
}

// A malformed body answers a fixed message: the JSON decoder's text names Go types and
// fields ("cannot unmarshal string into Go struct field ...") and must not reach the client.
func TestBadBodyMessageIsFixed(t *testing.T) {
	g := newRig(t)
	for _, tc := range []struct{ path, body string }{
		{"/approvals/per_1/reply", `{"reply":5}`},
		{"/approvals/per_1/reply", `{"reply":"once","extra":1}`},
		{"/approvals/per_1/reply", `{"reply":"once"} {}`},
		{"/approvals/per_1/reply", `{`},
		{"/approvals/per_1/reply", `[]`},
		{"/approvals/per_1/reply", ``},
		{"/sessions/s1/prompt", `{"text":["x"]}`},
		{"/sessions/s1/abort", `{"force":true}`},
	} {
		rec := g.call("POST", tc.path, tc.body)
		g.wantErr(rec, 400, "bad_request")
		var e struct{ Error struct{ Message string } }
		decode(t, rec, &e)
		if e.Error.Message != "invalid request body" {
			t.Errorf("%s %q: message %q, want the fixed \"invalid request body\"", tc.path, tc.body, e.Error.Message)
		}
	}
}

// post runs a POST in the background and fails if it does not answer within 5s.
func (g *rig) post(path, body string) *httptest.ResponseRecorder {
	g.t.Helper()
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- g.call("POST", path, body) }()
	select {
	case rec := <-done:
		return rec
	case <-time.After(5 * time.Second):
		g.t.Fatal("the handler outlived its timeout")
		return nil
	}
}

// The provider budget expiring is a provider failure, not an internal error: prompt and
// abort answer 502 with a node.error in the log, and a reply ends FAILED instead of
// staying DISPATCHED. The failure bookkeeping must not run on the expired context.
func TestPostTimeout(t *testing.T) {
	for _, tc := range []struct{ op, path, body string }{
		{"prompt", "/sessions/s1/prompt", `{"text":"hi"}`},
		{"abort", "/sessions/s1/abort", `{}`},
	} {
		t.Run(tc.op, func(t *testing.T) {
			g, _ := newGated(t)
			g.svc.ProviderTimeout = 50 * time.Millisecond
			g.wantErr(g.post(tc.path, tc.body), 502, "provider_error")
			if !slices.ContainsFunc(g.log(), func(e events.Event) bool {
				return e.Type == "node.error" && strings.Contains(string(e.Payload), `"op":"`+tc.op+`"`)
			}) {
				t.Fatalf("no node.error for the expired %s; log: %+v", tc.op, g.log())
			}
		})
	}
	t.Run("reply", func(t *testing.T) {
		g, _ := newGated(t)
		g.svc.ProviderTimeout = 50 * time.Millisecond
		g.ingest(asked("per_1", "s1"))
		rec := g.post("/approvals/per_1/reply", `{"reply":"once"}`)
		g.want(rec, 200, "ReplyResponse")
		var b replyBody
		decode(t, rec, &b)
		if b.State != "FAILED" {
			t.Fatalf("response state %q, want FAILED", b.State)
		}
		last, _, _ := g.st.Latest(ctx, b.CommandID)
		if !strings.Contains(string(last.Payload), `"state":"FAILED"`) || !strings.Contains(string(last.Payload), `"error_code":"provider_error"`) {
			t.Fatalf("latest transition %s, want FAILED provider_error (not stranded in DISPATCHED)", last.Payload)
		}
		if a := g.approvals(); len(a.Approvals) != 1 || a.Approvals[0].CommandState != "FAILED" {
			t.Fatalf("a FAILED command must keep its approval retryable: %+v", a)
		}
	})
}

// queued lets Abort hold Service.mu until its context ends, and a prompt succeed after 150ms
// unless its context ends first.
type queued struct {
	*fake.Fake
	entered chan struct{}
}

func (q *queued) Abort(c context.Context, _ string) error {
	q.entered <- struct{}{}
	<-c.Done()
	return c.Err()
}

func (q *queued) SendPrompt(c context.Context, _, _ string) error {
	select {
	case <-time.After(150 * time.Millisecond):
		return nil
	case <-c.Done():
		return c.Err()
	}
}

// Time spent waiting for Service.mu must not eat the provider budget: a prompt queued
// behind a slow abort still gets its full timeout once it holds the lock.
func TestPostTimeoutStartsAfterLock(t *testing.T) {
	var q *queued
	g := newRig(t, func(f *fake.Fake) provider.Provider {
		q = &queued{f, make(chan struct{}, 1)}
		return q
	})
	g.svc.ProviderTimeout = 400 * time.Millisecond
	abort := make(chan *httptest.ResponseRecorder, 1)
	go func() { abort <- g.call("POST", "/sessions/s1/abort", `{}`) }()
	<-q.entered // the abort holds Service.mu for the whole timeout
	prompt := make(chan *httptest.ResponseRecorder, 1)
	go func() { prompt <- g.call("POST", "/sessions/s2/prompt", `{"text":"hi"}`) }()
	for _, c := range []chan *httptest.ResponseRecorder{prompt, abort} {
		select {
		case rec := <-c:
			if c == abort {
				g.wantErr(rec, 502, "provider_error")
			} else {
				g.want(rec, 202, "")
			}
		case <-time.After(5 * time.Second):
			t.Fatal("a handler never answered")
		}
	}
}

func TestPathsDefined(t *testing.T) {
	doc := schematest.Doc(t)
	paths, _ := doc["paths"].(map[string]any)
	want := map[string]string{
		"/api/v1/approvals": "get", "/api/v1/approvals/{permission_id}/reply": "post", "/api/v1/sessions": "get",
		"/api/v1/events": "get", "/api/v1/sessions/{session_id}/prompt": "post", "/api/v1/sessions/{session_id}/abort": "post",
		"/api/v1/sessions/{session_id}/commands": "get", "/api/v1/projects/{project_id}/commands": "get",
		"/api/v1/ws": "get", "/api/v1/commands/{command_id}": "get", "/api/v1/node": "get", "/api/v1/node/config": "get",
		"/api/v1/auth/exchange": "post", "/api/v1/auth/devices": "get", "/api/v1/auth/devices/{id}": "delete",
		"/api/v1/auth/pairing-code": "post", "/api/v1/fs/dirs": "get", "/api/v1/projects/suggestions": "get",
	}
	for p, m := range want {
		item, _ := paths[p].(map[string]any)
		op, _ := item[m].(map[string]any)
		resp, _ := op["responses"].(map[string]any)
		if len(item) != 1 || op == nil || op["security"] == nil || resp["401"] == nil || resp["403"] == nil || resp["200"] == nil && resp["201"] == nil && resp["202"] == nil && resp["204"] == nil && resp["101"] == nil || p == "/api/v1/ws" && resp["503"] == nil || strings.HasPrefix(p, "/api/v1/commands/") && resp["404"] == nil {
			t.Errorf("%s: want exactly %s with security, 401, 403 and a success response; got %v", p, m, item)
		}
	}
	comps, _ := doc["components"].(map[string]any)
	if ss, _ := comps["securitySchemes"].(map[string]any); ss["bearer"] == nil {
		t.Error("components.securitySchemes.bearer is missing")
	}
	// every documented operation is actually routed: an unrouted one answers the 404/405 envelope
	g := newRig(t)
	// Path parameters are replaced by x below, so give x a row in the log carrying BOTH ids: a
	// routed endpoint that owns a documented 404 then answers its own way and reads as routed. An
	// unrouted path still answers "no such route", whose code is not_found too, so this weakens
	// nothing.
	if _, err := g.st.Append(ctx, nil, events.Event{TS: "t", Type: "node.abort", ProjectID: "x", SessionID: "x", Payload: []byte(`{}`)}); err != nil {
		t.Fatal(err)
	}
	g.f.SetMessages("x", nil) // the transcript route reads the provider, which must know x too
	param := regexp.MustCompile(`\{[^}]+\}`)
	for p, item := range paths {
		if strings.HasPrefix(p, "/api/v1/auth/") {
			continue // routed only with a Creds registry; TestAuthPathsRouted and the route sweep cover them
		}
		for m := range item.(map[string]any) {
			rec := g.call(strings.ToUpper(m), strings.TrimPrefix(param.ReplaceAllString(p, "x"), "/api/v1"), "")
			if b := rec.Body.String(); strings.Contains(b, `"not_found"`) || strings.Contains(b, `"method_not_allowed"`) {
				t.Errorf("%s %s is documented but not routed: %d %s", m, p, rec.Code, b)
			}
		}
	}
}

// the correlation_id filter is part of the contract: an optional, non-empty string query parameter
func TestEventsCorrelationParamDocumented(t *testing.T) {
	paths, _ := schematest.Doc(t)["paths"].(map[string]any)
	get, _ := paths["/api/v1/events"].(map[string]any)["get"].(map[string]any)
	params, _ := get["parameters"].([]any)
	for _, p := range params {
		m, _ := p.(map[string]any)
		if m["name"] != "correlation_id" {
			continue
		}
		s, _ := m["schema"].(map[string]any)
		if m["in"] != "query" || m["required"] == true || s["type"] != "string" || s["minLength"] != 1 { // YAML ints decode as int
			t.Fatalf("correlation_id: want an optional query string with minLength 1, got %v", m)
		}
		return
	}
	t.Fatal("listEvents does not document the correlation_id query parameter")
}

// the reply operation's idempotency contract: header parameter, Replayed header, 422, enum, shared schema
func TestIdempotencyDocumented(t *testing.T) {
	doc := schematest.Doc(t)
	get := func(m any, path ...string) map[string]any {
		cur, _ := m.(map[string]any)
		for _, k := range path {
			cur, _ = cur[k].(map[string]any)
		}
		return cur
	}
	comps := get(doc, "components")
	schemas := get(comps, "schemas")
	const keyRef = "#/components/schemas/IdempotencyKey"
	key := get(schemas, "IdempotencyKey")
	if key["type"] != "string" || key["minLength"] != 1 || key["maxLength"] != 255 || key["pattern"] != "^[!-~]+$" { // YAML ints decode as int
		t.Errorf("IdempotencyKey schema = %v", key)
	}
	for _, name := range []string{"CommandTransitionedPayload", "NodePromptPayload", "NodeAbortPayload"} {
		if r := get(schemas, name, "properties", "idempotency_key")["$ref"]; r != keyRef {
			t.Errorf("%s.idempotency_key $ref = %v, want %s", name, r, keyRef)
		}
	}
	for _, name := range []string{"NodeErrorPayload", "ProviderEventPayload", "PermissionAskedPayload"} {
		if get(schemas, name, "properties")["idempotency_key"] != nil {
			t.Errorf("%s declares idempotency_key", name)
		}
	}
	param := get(comps, "parameters", "IdempotencyKey")
	desc, _ := param["description"].(string)
	if param["name"] != "Idempotency-Key" || param["in"] != "header" || param["required"] == true ||
		get(param, "schema")["$ref"] != keyRef || !strings.Contains(desc, "not a secret") || !strings.Contains(desc, "/events") {
		t.Errorf("parameter IdempotencyKey = %v", param)
	}
	if hs := get(comps, "headers", "IdempotencyReplayed", "schema"); hs["type"] != "string" || hs["const"] != "true" {
		t.Errorf("header IdempotencyReplayed schema = %v", hs)
	}
	codes, _ := get(schemas, "Error", "properties", "error", "properties", "code")["enum"].([]any)
	if !slices.Contains(codes, any("idempotency_key_reused")) {
		t.Errorf("Error.code enum = %v, lacks idempotency_key_reused", codes)
	}
	op := get(doc, "paths", "/api/v1/approvals/{permission_id}/reply", "post")
	hasParam := false
	params, _ := op["parameters"].([]any)
	for _, p := range params {
		hasParam = hasParam || get(p)["$ref"] == "#/components/parameters/IdempotencyKey"
	}
	opDesc, _ := op["description"].(string)
	resp := get(op, "responses")
	hdr := get(resp, "200", "headers", "Idempotency-Replayed")["$ref"]
	if !hasParam || hdr != "#/components/headers/IdempotencyReplayed" || get(resp, "422")["$ref"] != "#/components/responses/Error" ||
		!strings.Contains(opDesc, "as 502 again") {
		t.Errorf("replyApproval: parameter %v, 200 header %v, 422 %v, description %q", hasParam, hdr, resp["422"], opDesc)
	}
	for _, tc := range []struct{ path, ok string }{{"/api/v1/sessions/{session_id}/prompt", "202"}, {"/api/v1/sessions/{session_id}/abort", "204"}} {
		op := get(doc, "paths", tc.path, "post")
		hasParam := false
		params, _ := op["parameters"].([]any)
		for _, p := range params {
			hasParam = hasParam || get(p)["$ref"] == "#/components/parameters/IdempotencyKey"
		}
		desc, _ := op["description"].(string)
		resp := get(op, "responses")
		hdr := get(resp, tc.ok, "headers", "Idempotency-Replayed")["$ref"]
		if !hasParam || hdr != "#/components/headers/IdempotencyReplayed" || get(resp, "422")["$ref"] != "#/components/responses/Error" ||
			!strings.Contains(desc, "as 502 again") || get(resp, "502")["headers"] != nil { // S3: the replayed 502 is prose only
			t.Errorf("%s: parameter %v, %s header %v, 422 %v, 502 headers %v, description %q", tc.path, hasParam, tc.ok, hdr, resp["422"], get(resp, "502")["headers"], desc)
		}
	}
}

func TestNewHandlersDefaults(t *testing.T) {
	h := newHandlers(Config{}, nil, nil, nil)
	if h.writeTimeout != 10*time.Second || h.ping != 25*time.Second || cap(h.sem) != 16 {
		t.Fatalf("writeTimeout %v ping %v cap(sem) %d, want 10s 25s 16", h.writeTimeout, h.ping, cap(h.sem))
	}
}

func TestNewHandlersOverride(t *testing.T) {
	h := newHandlers(Config{WriteTimeout: 3 * time.Second, PingInterval: 7 * time.Second, MaxConns: 2}, nil, nil, nil)
	if h.writeTimeout != 3*time.Second || h.ping != 7*time.Second || cap(h.sem) != 2 {
		t.Fatalf("writeTimeout %v ping %v cap(sem) %d, want 3s 7s 2", h.writeTimeout, h.ping, cap(h.sem))
	}
}

// callRaw is call with the headers assigned verbatim (no Set, no delete): a present-empty value
// and two values of one header reach the handler exactly as written. Content-Type and
// Authorization are defaults h may override.
func (g *rig) callRaw(method, path, body string, h http.Header) *httptest.ResponseRecorder {
	g.t.Helper()
	r := httptest.NewRequest(method, base+"/api/v1"+path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+tok)
	r.Header.Set("Content-Type", "application/json")
	for k, vs := range h {
		r.Header[k] = vs
	}
	rec := httptest.NewRecorder()
	g.srv.ServeHTTP(rec, r)
	return rec
}

const keyHdr, replayedHdr = "Idempotency-Key", "Idempotency-Replayed"

// replyKeyed posts a reply for pid with the given Idempotency-Key values (none: no header).
func (g *rig) replyKeyed(pid, reply string, keys ...string) *httptest.ResponseRecorder {
	g.t.Helper()
	h := http.Header{}
	if keys != nil {
		h[keyHdr] = keys
	}
	return g.callRaw("POST", "/approvals/"+pid+"/reply", `{"reply":"`+reply+`"}`, h)
}

func (g *rig) mustReplyKeyed(pid, reply, key string) replyBody {
	g.t.Helper()
	rec := g.replyKeyed(pid, reply, key)
	g.want(rec, 200, "ReplyResponse")
	var b replyBody
	decode(g.t, rec, &b)
	return b
}

func TestIdempotencyKeyHeader(t *testing.T) {
	for _, tc := range []struct{ name, key string }{
		{"one char", "!"}, {"last visible char", "~"}, {"255 chars", strings.Repeat("k", 255)}, {"typical", "6f1c-uuid_like.key:1"},
	} {
		t.Run("accepts "+tc.name, func(t *testing.T) {
			g := newRig(t)
			g.ingest(asked("per_1", "s1"))
			g.mustReplyKeyed("per_1", "once", tc.key)
		})
	}
	t.Run("absent is keyless", func(t *testing.T) {
		g := newRig(t)
		g.ingest(asked("per_1", "s1"))
		first := g.reply("per_1", "once")
		second := g.reply("per_1", "once") // no key: a new request, not a replay
		if first.State != "ACKNOWLEDGED" || second.State != "REJECTED" || second.Reason != "already_resolved" || second.CommandID == first.CommandID {
			t.Fatalf("first %+v second %+v", first, second)
		}
	})
	for _, tc := range []struct {
		name string
		keys []string
	}{
		{"present but empty", []string{""}},
		{"256 chars", []string{strings.Repeat("z", 256)}},
		{"space inside", []string{"zq9 b"}},
		{"tab", []string{"zq9\tb"}},
		{"newline", []string{"zq9\nb"}},
		{"non-ASCII", []string{"zq9é"}},
		{"DEL", []string{"zq9\x7f"}},
		{"leading space", []string{" zq9"}},
		{"two values", []string{"zq9a", "zq9b"}},
		{"same value twice", []string{"zq9a", "zq9a"}},
	} {
		t.Run("rejects "+tc.name, func(t *testing.T) {
			g := newRig(t)
			g.ingest(asked("per_1", "s1"))
			before := len(g.log())
			rec := g.replyKeyed("per_1", "once", tc.keys...)
			g.wantErr(rec, 400, "bad_request")
			for _, k := range tc.keys {
				if k != "" && strings.Contains(rec.Body.String(), k) {
					t.Fatalf("the 400 echoes the key: %q", rec.Body)
				}
			}
			if strings.Contains(rec.Body.String(), "zq9") || len(g.log()) != before || len(g.f.Calls) != 0 {
				t.Fatalf("a bad key must change nothing: body %q, log %d -> %d, calls %+v", rec.Body, before, len(g.log()), g.f.Calls)
			}
			if rec.Header().Get(replayedHdr) != "" {
				t.Fatal("a 400 is not a replay")
			}
		})
	}
	t.Run("checked before the body", func(t *testing.T) {
		g := newRig(t)
		g.ingest(asked("per_1", "s1"))
		rec := g.callRaw("POST", "/approvals/per_1/reply", `{"reply":"once"}`, http.Header{keyHdr: {"zq9 b"}, "Content-Type": {"text/plain"}})
		g.wantErr(rec, 400, "bad_request") // not 415: the key is read first
		rec = g.callRaw("POST", "/approvals/per_1/reply", `{"reply":`, http.Header{keyHdr: {"zq9 b"}})
		g.wantErr(rec, 400, "bad_request")
		if strings.Contains(rec.Body.String(), "zq9") || len(g.f.Calls) != 0 {
			t.Fatalf("echoed or called: %q %+v", rec.Body, g.f.Calls)
		}
	})
}

func TestKeyCaseAndNoTrim(t *testing.T) {
	g := newRig(t)
	g.ingest(asked("per_1", "s1"), asked("per_2", "s1"))
	a, b := g.mustReplyKeyed("per_1", "once", "Abc"), g.mustReplyKeyed("per_2", "once", "abc")
	if a.CommandID == b.CommandID || a.State != "ACKNOWLEDGED" || b.State != "ACKNOWLEDGED" {
		t.Fatalf("Abc and abc are two keys, two commands: %+v %+v", a, b)
	}
	stored := map[string]string{} // command id -> key of its REQUESTED row
	for _, e := range g.log() {
		var p struct {
			Key   string `json:"idempotency_key"`
			State string
		}
		if e.Type == "command.transitioned" && json.Unmarshal(e.Payload, &p) == nil && p.State == "REQUESTED" {
			stored[e.CorrelationID] = p.Key
		}
	}
	if stored[a.CommandID] != "Abc" || stored[b.CommandID] != "abc" {
		t.Fatalf("keys must be stored verbatim: %v", stored)
	}
	g.wantErr(g.replyKeyed("per_1", "once", " abc"), 400, "bad_request") // not trimmed
	g.wantErr(g.replyKeyed("per_1", "once", "abc "), 400, "bad_request")
}

func TestReplayHeaders(t *testing.T) {
	t.Run("first call has no header, replay has it with the same id", func(t *testing.T) {
		g := newRig(t)
		g.ingest(asked("per_1", "s1"))
		rec := g.replyKeyed("per_1", "once", "k1")
		g.want(rec, 200, "ReplyResponse")
		if v, ok := rec.Header()[replayedHdr]; ok {
			t.Fatalf("the first call carries %s: %q", replayedHdr, v)
		}
		var first, again replyBody
		decode(t, rec, &first)
		before := len(g.log())
		rec = g.replyKeyed("per_1", "once", "k1")
		g.want(rec, 200, "ReplyResponse")
		decode(t, rec, &again)
		if got := rec.Header().Values(replayedHdr); !slices.Equal(got, []string{"true"}) {
			t.Fatalf("%s = %q, want exactly true", replayedHdr, got)
		}
		if again.CommandID != first.CommandID || len(g.f.Calls) != 1 || len(g.log()) != before {
			t.Fatalf("replay %+v vs first %+v; calls %d, log %d -> %d (a replay writes nothing)", again, first, len(g.f.Calls), before, len(g.log()))
		}
	})
	t.Run("422 has no header and a valid Error body", func(t *testing.T) {
		g := newRig(t)
		g.ingest(asked("per_1", "s1"))
		g.mustReplyKeyed("per_1", "once", "k1")
		before := len(g.log())
		rec := g.replyKeyed("per_1", "reject", "k1")
		g.wantErr(rec, 422, "idempotency_key_reused")
		if _, ok := rec.Header()[replayedHdr]; ok || len(g.log()) != before || len(g.f.Calls) != 1 {
			t.Fatalf("a 422 is not a replay and writes nothing: header %q, log %d -> %d, calls %d", rec.Header(), before, len(g.log()), len(g.f.Calls))
		}
	})
	t.Run("unknown permission does not consume the key", func(t *testing.T) {
		g := newRig(t)
		rec := g.replyKeyed("per_1", "once", "k1")
		g.wantErr(rec, 404, "unknown_permission")
		if _, ok := rec.Header()[replayedHdr]; ok || len(g.log()) != 0 {
			t.Fatalf("404: header %q, log %d", rec.Header(), len(g.log()))
		}
		g.ingest(asked("per_1", "s1"))
		rec = g.replyKeyed("per_1", "once", "k1") // the key is still free: a first call, not a replay
		g.want(rec, 200, "ReplyResponse")
		if _, ok := rec.Header()[replayedHdr]; ok {
			t.Fatal("the key was consumed by the 404")
		}
	})
}

func TestReplyReplayReturnsCurrentState(t *testing.T) {
	replay := func(g *rig, first replyBody) (again replyBody, rec *httptest.ResponseRecorder) {
		rec = g.replyKeyed("per_1", "once", "k1")
		g.want(rec, 200, "ReplyResponse")
		decode(g.t, rec, &again)
		if again.CommandID != first.CommandID || rec.Header().Get(replayedHdr) != "true" {
			g.t.Fatalf("first %+v replay %+v header %q: same command, flagged", first, again, rec.Header())
		}
		return again, rec
	}
	t.Run("current, not frozen", func(t *testing.T) {
		g := newRig(t)
		g.ingest(asked("per_1", "s1"))
		first := g.mustReplyKeyed("per_1", "once", "k1")
		g.ingest(replied("per_1", "s1"), sessStatus("s1", "idle"))
		if again, _ := replay(g, first); first.State != "ACKNOWLEDGED" || again.State != "SUCCEEDED" {
			t.Fatalf("first %+v replay %+v: the replay reports the state now", first, again)
		}
	})
	t.Run("failed original replays as is", func(t *testing.T) {
		g := newRig(t)
		g.f.OnReply = func(fake.Call) ([]provider.Event, error) { return nil, errors.New("boom") }
		g.ingest(asked("per_1", "s1"))
		first := g.mustReplyKeyed("per_1", "once", "k1")
		if again, _ := replay(g, first); first.State != "FAILED" || again != first || len(g.f.Calls) != 1 {
			t.Fatalf("first %+v replay %+v calls %d: the key stays consumed, no retry", first, again, len(g.f.Calls))
		}
	})
	t.Run("rejected original replays as is", func(t *testing.T) {
		g := newRig(t)
		g.ingest(asked("per_1", "s1"))
		g.reply("per_1", "once")
		first := g.mustReplyKeyed("per_1", "once", "k1")
		if again, _ := replay(g, first); first.State != "REJECTED" || first.Reason != "already_resolved" || again != first || len(g.f.Calls) != 1 {
			t.Fatalf("first %+v replay %+v calls %d", first, again, len(g.f.Calls))
		}
	})
}

func TestKeyVisibleInEventsAndTrace(t *testing.T) {
	g := newRig(t)
	g.ingest(asked("per_1", "s1"))
	id := g.mustReplyKeyed("per_1", "once", "k-visible").CommandID
	g.ingest(replied("per_1", "s1"), sessStatus("s1", "idle"))
	keyOf := func(e events.Event) string {
		var p struct {
			Key string `json:"idempotency_key"`
		}
		json.Unmarshal(e.Payload, &p)
		return p.Key
	}
	holders := 0
	for _, e := range g.page("").Events {
		if keyOf(e) != "" {
			holders++
			if e.CorrelationID != id || e.Type != "command.transitioned" || !strings.Contains(string(e.Payload), `"REQUESTED"`) || keyOf(e) != "k-visible" {
				t.Fatalf("only the REQUESTED row carries the key: %+v", e)
			}
		}
	}
	b, raw := g.trace(id)
	if holders != 1 || len(b.Events) == 0 || keyOf(b.Events[0]) != "k-visible" {
		t.Fatalf("%d key holders in /events; trace events[0] %+v", holders, b.Events)
	}
	for _, e := range b.Events[1:] {
		if keyOf(e) != "" {
			t.Fatalf("a later row carries the key: %+v", e)
		}
	}
	if _, has := viewKeys(t, raw)["idempotency_key"]; has {
		t.Fatalf("the command view must not expose the key: %s", raw)
	}
	if v, _ := json.Marshal(b.Command); strings.Contains(string(v), "k-visible") {
		t.Fatalf("View carries the key: %s", v)
	}
}

func TestKeyReuseMessageLeaksNothing(t *testing.T) {
	const key = "zq9-secret-key"
	leaks := func(t *testing.T, body string, more ...string) {
		t.Helper()
		for _, leak := range append([]string{key, "zq9", "per_"}, more...) {
			if strings.Contains(body, leak) {
				t.Fatalf("the 422 body leaks %q: %s", leak, body)
			}
		}
	}
	t.Run("other reply", func(t *testing.T) {
		g := newRig(t)
		g.ingest(asked("per_zq9perm", "s1"))
		g.mustReplyKeyed("per_zq9perm", "once", key)
		rec := g.replyKeyed("per_zq9perm", "reject", key)
		g.wantErr(rec, 422, "idempotency_key_reused")
		leaks(t, rec.Body.String(), "reject", "once")
	})
	t.Run("key first used on a prompt", func(t *testing.T) {
		g := newRig(t)
		g.ingest(asked("per_1", "s1"))
		// PromptKeyed arrives with the prompt/abort handlers: seed the origin row it would write
		if _, err := g.st.Append(ctx, nil, events.Event{TS: "t", Type: "node.prompt", SessionID: "s1", CorrelationID: "op-0000000000000001",
			Payload: []byte(`{"session_id":"s1","text":"hello","idempotency_key":"` + key + `"}`)}); err != nil {
			t.Fatal(err)
		}
		before := len(g.log())
		rec := g.replyKeyed("per_1", "once", key)
		g.wantErr(rec, 422, "idempotency_key_reused")
		leaks(t, rec.Body.String(), "hello")
		if len(g.log()) != before || len(g.f.Calls) != 0 {
			t.Fatalf("cross-endpoint reuse writes nothing: log %d -> %d, calls %+v", before, len(g.log()), g.f.Calls)
		}
	})
}

// fail maps the idempotency conflict to a fixed 422; the unique-index backstop (a writer bug under
// the service lock) stays a 500 and never a 2xx.
func TestFailMapping(t *testing.T) {
	h := newHandlers(cfg(), nil, nil, nil)
	for _, tc := range []struct {
		name   string
		err    error
		status int
		code   string
	}{
		{"conflict", commands.ErrIdempotencyConflict, 422, "idempotency_key_reused"},
		{"wrapped conflict", fmt.Errorf("zq9 wrap: %w", commands.ErrIdempotencyConflict), 422, "idempotency_key_reused"},
		{"unique backstop", fmt.Errorf("zq9 wrap: %w", events.ErrUnique), 500, "internal"},
		{"unknown permission", commands.ErrUnknownPermission, 404, "unknown_permission"},
		{"provider", fmt.Errorf("zq9 wrap: %w", commands.ErrProvider), 502, "provider_error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			h.fail(rec, httptest.NewRequest("POST", "/x", nil), tc.err)
			var e struct{ Error struct{ Code string } }
			decode(t, rec, &e)
			if rec.Code != tc.status || e.Error.Code != tc.code || strings.Contains(rec.Body.String(), "zq9") || rec.Header().Get(replayedHdr) != "" {
				t.Fatalf("%d %q header %q, want %d %s with the fixed message", rec.Code, rec.Body, rec.Header(), tc.status, tc.code)
			}
		})
	}
}

// opKind is one of the two keyed fire-and-forget endpoints; other is a body that conflicts with ok.
type opKind struct {
	name, path, ok, other string
	status                int
}

// abortCounts fails every Abort and counts them (the fake does not see a failing wrapper's calls).
type abortCounts struct {
	*fake.Fake
	n *int
}

func (a abortCounts) Abort(context.Context, string) error { *a.n++; return errors.New("boom-secret") }

var opKinds = []opKind{
	{"prompt", "/sessions/s1/prompt", `{"text":"hi"}`, `{"text":"bye"}`, 202},
	{"abort", "/sessions/s1/abort", `{}`, "", 204},
}

func (g *rig) keyedPost(path, body string, keys ...string) *httptest.ResponseRecorder {
	g.t.Helper()
	h := http.Header{}
	if keys != nil {
		h[keyHdr] = keys
	}
	return g.callRaw("POST", path, body, h)
}

func TestPromptAbortKeyHeader(t *testing.T) {
	for _, op := range opKinds {
		t.Run(op.name+" accepts", func(t *testing.T) {
			for _, k := range []string{"!", "~", strings.Repeat("k", 255), "6f1c-uuid_like.key:1"} {
				g := newRig(t)
				g.want(g.keyedPost(op.path, op.ok, k), op.status, "")
			}
		})
		t.Run(op.name+" absent is keyless", func(t *testing.T) {
			g := newRig(t)
			g.want(g.keyedPost(op.path, op.ok), op.status, "")
			g.want(g.keyedPost(op.path, op.ok), op.status, "") // a second request, not a replay
			if len(g.f.Calls) != 2 || len(g.log()) != 2 || strings.Contains(string(g.log()[0].Payload), "idempotency_key") {
				t.Fatalf("calls %+v log %+v", g.f.Calls, g.log())
			}
		})
		for _, tc := range []struct {
			name string
			keys []string
		}{
			{"present but empty", []string{""}}, {"256 chars", []string{strings.Repeat("z", 256)}}, {"space inside", []string{"zq9 b"}},
			{"tab", []string{"zq9\tb"}}, {"non-ASCII", []string{"zq9é"}}, {"two values", []string{"zq9a", "zq9b"}},
		} {
			t.Run(op.name+" rejects "+tc.name, func(t *testing.T) {
				g := newRig(t)
				rec := g.keyedPost(op.path, op.ok, tc.keys...)
				g.wantErr(rec, 400, "bad_request")
				if strings.Contains(rec.Body.String(), "zq9") || len(g.log()) != 0 || len(g.f.Calls) != 0 || rec.Header().Get(replayedHdr) != "" {
					t.Fatalf("a bad key must change nothing: body %q, log %+v, calls %+v", rec.Body, g.log(), g.f.Calls)
				}
			})
		}
		t.Run(op.name+" key checked before the body", func(t *testing.T) {
			g := newRig(t)
			rec := g.callRaw("POST", op.path, op.ok, http.Header{keyHdr: {"zq9 b"}, "Content-Type": {"text/plain"}})
			g.wantErr(rec, 400, "bad_request") // not 415
			rec = g.callRaw("POST", op.path, `{"zq9":`, http.Header{keyHdr: {"zq9 b"}})
			g.wantErr(rec, 400, "bad_request")
			if strings.Contains(rec.Body.String(), "zq9") || len(g.f.Calls) != 0 {
				t.Fatalf("echoed or called: %q %+v", rec.Body, g.f.Calls)
			}
		})
	}
}

func TestPromptAbortReplayHeaders(t *testing.T) {
	for _, op := range opKinds {
		t.Run(op.name+" replay", func(t *testing.T) {
			g := newRig(t)
			first := g.keyedPost(op.path, op.ok, "k1")
			g.want(first, op.status, "")
			if v, has := first.Header()[replayedHdr]; has {
				t.Fatalf("the first call carries %s: %q", replayedHdr, v)
			}
			before := len(g.log())
			again := g.keyedPost(op.path, op.ok, "k1")
			g.want(again, op.status, "")
			if got := again.Header().Values(replayedHdr); !slices.Equal(got, []string{"true"}) {
				t.Fatalf("%s = %q, want exactly true", replayedHdr, got)
			}
			if len(g.f.Calls) != 1 || len(g.log()) != before {
				t.Fatalf("a replay writes nothing and calls no provider: calls %+v, log %d -> %d", g.f.Calls, before, len(g.log()))
			}
		})
		t.Run(op.name+" other request is 422 with no header", func(t *testing.T) {
			g := newRig(t)
			g.want(g.keyedPost(op.path, op.ok, "k1"), op.status, "")
			before := len(g.log())
			path, body := op.path, op.other
			if op.name == "abort" {
				path, body = "/sessions/s2/abort", op.ok // abort differs by session only
			}
			rec := g.keyedPost(path, body, "k1")
			g.wantErr(rec, 422, "idempotency_key_reused")
			if _, has := rec.Header()[replayedHdr]; has || len(g.log()) != before || len(g.f.Calls) != 1 {
				t.Fatalf("a 422 is not a replay and writes nothing: header %q, log %d -> %d, calls %+v", rec.Header(), before, len(g.log()), g.f.Calls)
			}
		})
	}
	t.Run("prompt replay of a failed original is 502 again, flagged", func(t *testing.T) {
		g := newRig(t)
		g.f.OnPrompt = func(fake.Call) ([]provider.Event, error) { return nil, errors.New("boom-secret") }
		first := g.keyedPost("/sessions/s1/prompt", `{"text":"hi"}`, "k1")
		g.wantErr(first, 502, "provider_error")
		if _, has := first.Header()[replayedHdr]; has {
			t.Fatalf("the first call carries %s", replayedHdr)
		}
		before := len(g.log())
		again := g.keyedPost("/sessions/s1/prompt", `{"text":"hi"}`, "k1")
		g.wantErr(again, 502, "provider_error")
		if got := again.Header().Values(replayedHdr); !slices.Equal(got, []string{"true"}) {
			t.Fatalf("%s = %q, want exactly true on the replayed 502", replayedHdr, got)
		}
		if strings.Contains(again.Body.String(), "boom") || len(g.f.Calls) != 1 || len(g.log()) != before {
			t.Fatalf("body %q, calls %d, log %d -> %d: no new row, no provider call", again.Body, len(g.f.Calls), before, len(g.log()))
		}
	})
	t.Run("abort replay of a failed original is 502 again, flagged", func(t *testing.T) {
		n := 0
		g := newRig(t, func(f *fake.Fake) provider.Provider { return abortCounts{f, &n} })
		g.wantErr(g.keyedPost("/sessions/s1/abort", `{}`, "k1"), 502, "provider_error")
		before := len(g.log())
		again := g.keyedPost("/sessions/s1/abort", `{}`, "k1")
		g.wantErr(again, 502, "provider_error")
		if got := again.Header().Values(replayedHdr); !slices.Equal(got, []string{"true"}) {
			t.Fatalf("%s = %q, want exactly true on the replayed 502", replayedHdr, got)
		}
		if n != 1 || len(g.log()) != before {
			t.Fatalf("provider aborts %d, log %d -> %d: no new row, no provider call", n, before, len(g.log()))
		}
	})
	t.Run("abort replay cancels nothing", func(t *testing.T) {
		g := newRig(t)
		g.want(g.keyedPost("/sessions/s1/abort", `{}`, "k1"), 204, "")
		g.ingest(asked("per_1", "s1"))
		c := g.reply("per_1", "once") // a newer open command on the same session
		before := len(g.log())
		rec := g.keyedPost("/sessions/s1/abort", `{}`, "k1")
		g.want(rec, 204, "")
		if st, _ := g.st.LatestState(ctx, c.CommandID); st != "ACKNOWLEDGED" || rec.Header().Get(replayedHdr) != "true" || len(g.log()) != before {
			t.Fatalf("state %s header %q log %d -> %d: the replay must not cancel the newer command", st, rec.Header(), before, len(g.log()))
		}
	})
	t.Run("one key across endpoints is 422", func(t *testing.T) {
		g := newRig(t)
		g.ingest(asked("per_1", "s1"))
		g.mustReplyKeyed("per_1", "once", "kr")
		g.want(g.keyedPost("/sessions/s1/prompt", `{"text":"hi"}`, "kp"), 202, "")
		before := len(g.log())
		for _, tc := range [][3]string{{"/sessions/s1/prompt", `{"text":"hi"}`, "kr"}, {"/sessions/s1/abort", `{}`, "kp"}, {"/sessions/s1/prompt", `{"text":"hi"}`, "kp2"}} {
			rec := g.keyedPost(tc[0], tc[1], tc[2])
			if tc[2] == "kp2" {
				g.want(rec, 202, "") // a fresh key still works
				continue
			}
			g.wantErr(rec, 422, "idempotency_key_reused")
		}
		g.wantErr(g.replyKeyed("per_1", "once", "kp"), 422, "idempotency_key_reused")
		if len(g.log()) != before+1 { // only the fresh-key prompt wrote (its node.prompt)
			t.Fatalf("log %d -> %d", before, len(g.log()))
		}
	})
}

func TestPromptKeyReuseMessageLeaksNothing(t *testing.T) {
	g := newRig(t)
	g.want(g.keyedPost("/sessions/s1/prompt", `{"text":"hi"}`, "zq9-secret-key"), 202, "")
	rec := g.keyedPost("/sessions/s1/prompt", `{"text":"bye"}`, "zq9-secret-key")
	g.wantErr(rec, 422, "idempotency_key_reused")
	for _, leak := range []string{"zq9", "hi", "bye", "s1"} {
		if strings.Contains(rec.Body.String(), leak) {
			t.Fatalf("the 422 body leaks %q: %s", leak, rec.Body)
		}
	}
}

// --- /git/status ---------------------------------------------------------------------------------

// gitStatusBody mirrors the GitStatus schema: the file list, the stat and the diff the operator
// reads, plus the two booleans that say whether either was cut short.
type gitStatusBody struct {
	Status string `json:"status"`
	Files  []struct {
		Path   string `json:"path"`
		Status string `json:"status"`
	} `json:"files"`
	DiffStat   string `json:"diff_stat"`
	Diff       string `json:"diff"`
	Truncated  bool   `json:"truncated"`
	NotGitRepo bool   `json:"not_git_repo"`
}

func (b gitStatusBody) paths() []string {
	out := make([]string, 0, len(b.Files))
	for _, f := range b.Files {
		out = append(out, f.Path)
	}
	return out
}

// gitRepo makes a real work tree with every given file committed. The handler has to shell out to
// git for the assertions to mean anything, and the fixture controls what the diff contains.
func gitRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	gitIn(t, dir, "init")
	names := slices.Sorted(maps.Keys(files))
	for _, name := range names {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(files[name]), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	gitIn(t, dir, append([]string{"add", "--"}, names...)...)
	gitIn(t, dir, "commit", "-m", "seed")
	return dir
}

// gitIn runs one fixture git command in dir. The -c flags make the fixture independent of the
// machine: no global identity to borrow and no line-ending rewrite that would empty the diff it is
// supposed to produce.
func gitIn(t *testing.T, dir string, args ...string) {
	t.Helper()
	full := append([]string{"-C", dir, "-c", "user.email=t@example.com", "-c", "user.name=t",
		"-c", "core.autocrlf=false", "-c", "commit.gpgsign=false"}, args...)
	if out, err := exec.Command("git", full...).CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func writeFile(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (g *rig) gitStatusOf(dir string) gitStatusBody {
	g.t.Helper()
	g.f.AddSession(provider.Session{ID: "s1", ProjectID: "p1", Directory: dir})
	rec := g.call("GET", "/git/status?session_id=s1", "")
	g.want(rec, 200, "GitStatus")
	var b gitStatusBody
	decode(g.t, rec, &b)
	return b
}

func TestGitStatusCleanRepo(t *testing.T) {
	g := newRig(t)
	b := g.gitStatusOf(gitRepo(t, map[string]string{"tracked.txt": "one\n"}))
	if b.NotGitRepo || b.Truncated {
		t.Fatalf("a clean work tree is neither absent nor truncated: %+v", b)
	}
	if b.Files == nil || len(b.Files) != 0 {
		t.Fatalf("files must be an empty array, got %#v", b.Files)
	}
	if b.Diff != "" || b.DiffStat != "" {
		t.Fatalf("a clean work tree has no diff to show: %+v", b)
	}
}

func TestGitStatusReportsDirtyFilesWithRepoRelativePaths(t *testing.T) {
	g := newRig(t)
	dir := gitRepo(t, map[string]string{"tracked.txt": "one\n", ".gitignore": "ignored.txt\n"})
	writeFile(t, dir, "tracked.txt", "one\ntwo\n") // modified, unstaged
	writeFile(t, dir, "added.txt", "new\n")        // untracked
	writeFile(t, dir, "ignored.txt", "hidden\n")   // covered by .gitignore

	b := g.gitStatusOf(dir)
	got := b.paths()
	slices.Sort(got)
	if !slices.Equal(got, []string{"added.txt", "tracked.txt"}) {
		t.Fatalf("files = %v, want added.txt and tracked.txt only (%+v)", got, b.Files)
	}
	if c := b.Files[0].Status + b.Files[1].Status; c == "" {
		t.Fatalf("every file needs its porcelain status code: %+v", b.Files)
	}
	// the diff is the reason for the endpoint, and the file list stays complete even when it is cut
	if !strings.Contains(b.Diff, "tracked.txt") || !strings.Contains(b.Diff, "+two") {
		t.Fatalf("diff does not show the edit: %q", b.Diff)
	}
	if !strings.Contains(b.DiffStat, "tracked.txt") {
		t.Fatalf("diff_stat does not name the file: %q", b.DiffStat)
	}
	// the tree can be anywhere on disk; answering with its absolute path would publish it
	if strings.Contains(b.Status+b.Diff+b.DiffStat, dir) {
		t.Fatalf("the response carries the absolute directory %q", dir)
	}
	for _, f := range b.Files {
		if filepath.IsAbs(f.Path) || strings.HasPrefix(f.Path, "/") {
			t.Fatalf("path %q is not repo-root-relative", f.Path)
		}
	}
}

// The two porcelain characters are index then work tree, so " M" (unstaged) and "M " (staged)
// mean different things; trimming them would make the two indistinguishable.
func TestGitStatusKeepsTheRawPorcelainCode(t *testing.T) {
	g := newRig(t)
	dir := gitRepo(t, map[string]string{"unstaged.txt": "one\n", "staged.txt": "one\n"})
	writeFile(t, dir, "unstaged.txt", "one\ntwo\n")
	writeFile(t, dir, "staged.txt", "one\ntwo\n")
	gitIn(t, dir, "add", "--", "staged.txt")
	writeFile(t, dir, "added.txt", "new\n")

	b := g.gitStatusOf(dir)
	got := map[string]string{}
	for _, f := range b.Files {
		got[f.Path] = f.Status
	}
	want := map[string]string{"unstaged.txt": " M", "staged.txt": "M ", "added.txt": "??"}
	if !maps.Equal(got, want) {
		t.Fatalf("status codes = %q, want %q", got, want)
	}
}

// A staged edit is still a change the operator has to see, so the diff runs against HEAD rather
// than the index.
func TestGitStatusDiffsStagedChangesAgainstHEAD(t *testing.T) {
	g := newRig(t)
	dir := gitRepo(t, map[string]string{"staged.txt": "one\n", "unstaged.txt": "one\n"})
	writeFile(t, dir, "staged.txt", "one\nstaged\n")
	gitIn(t, dir, "add", "--", "staged.txt")
	writeFile(t, dir, "unstaged.txt", "one\nunstaged\n")

	b := g.gitStatusOf(dir)
	for _, want := range []string{"+staged", "+unstaged"} {
		if !strings.Contains(b.Diff, want) {
			t.Fatalf("diff is missing %q: %q", want, b.Diff)
		}
	}
	if !strings.Contains(b.DiffStat, "staged.txt") || !strings.Contains(b.DiffStat, "unstaged.txt") {
		t.Fatalf("diff_stat must name both files: %q", b.DiffStat)
	}
}

// A repository with no commit yet has no HEAD to diff against; its staged files are compared with
// the empty tree instead of failing the request.
func TestGitStatusOnAnUnbornBranch(t *testing.T) {
	g := newRig(t)
	dir := t.TempDir()
	gitIn(t, dir, "init")
	writeFile(t, dir, "first.txt", "hello\n")
	gitIn(t, dir, "add", "--", "first.txt")

	b := g.gitStatusOf(dir)
	if b.NotGitRepo {
		t.Fatal("an unborn branch is still a work tree")
	}
	if !strings.Contains(b.Diff, "+hello") || !strings.Contains(b.DiffStat, "first.txt") {
		t.Fatalf("the staged first file must show: diff %q stat %q", b.Diff, b.DiffStat)
	}
}

func TestGitStatusTruncatesTheDiffButNotTheFileList(t *testing.T) {
	g := newRig(t)
	many := &strings.Builder{}
	for i := range 600 {
		fmt.Fprintf(many, "line %d\n", i)
	}
	dir := gitRepo(t, map[string]string{"big.txt": many.String()})
	var changed strings.Builder
	for i := range 600 {
		fmt.Fprintf(&changed, "changed %d\n", i)
	}
	writeFile(t, dir, "big.txt", changed.String())

	b := g.gitStatusOf(dir)
	if !b.Truncated {
		t.Fatalf("1200 diff lines must be capped: %+v", b)
	}
	if got := len(strings.Split(b.Diff, "\n")); got != 500 {
		t.Fatalf("diff kept %d lines, want exactly 500", got)
	}
	if got := b.paths(); !slices.Equal(got, []string{"big.txt"}) {
		t.Fatalf("the file list must survive truncation, got %v", got)
	}
}

func TestGitStatusOnAPlainDirectory(t *testing.T) {
	g := newRig(t)
	b := g.gitStatusOf(t.TempDir())
	if !b.NotGitRepo {
		t.Fatalf("a directory with no work tree says so: %+v", b)
	}
	if b.Diff != "" || b.DiffStat != "" || len(b.Files) != 0 {
		t.Fatalf("there is no tree to report: %+v", b)
	}
}

func TestGitStatusUnknownSessionIs404(t *testing.T) {
	g := newRig(t)
	g.f.AddSession(provider.Session{ID: "s1", Directory: gitRepo(t, map[string]string{"a.txt": "a\n"})})
	g.wantErr(g.call("GET", "/git/status?session_id=nope", ""), 404, "not_found")
}

func TestGitStatusMissingSessionIDIs400(t *testing.T) {
	g := newRig(t)
	g.f.AddSession(provider.Session{ID: "s1", Directory: t.TempDir()})
	g.wantErr(g.call("GET", "/git/status", ""), 400, "bad_request")
}

func TestGitStatusWithoutGitIs503(t *testing.T) {
	g := newRig(t)
	dir := t.TempDir()
	g.f.AddSession(provider.Session{ID: "s1", Directory: dir})
	t.Setenv("PATH", "") // the binary is gone, not the work tree
	rec := g.call("GET", "/git/status?session_id=s1", "")
	g.wantErr(rec, 503, "git_unavailable")
	if strings.Contains(rec.Body.String(), dir) {
		t.Fatalf("the 503 body leaks a path: %s", rec.Body)
	}
}

func TestGitStatusNeedsTheToken(t *testing.T) {
	g := newRig(t)
	g.f.AddSession(provider.Session{ID: "s1", Directory: t.TempDir()})
	g.wantErr(g.call("GET", "/git/status?session_id=s1", "", "Authorization", ""), 401, "unauthorized")
}

// seedCmd appends one command.transitioned row of sid. Each row gets its own ts, so a
// command's created_at (its first row) and updated_at (its newest row) can be told apart.
func (g *rig) seedCmd(sid, corr, state, ts string) {
	g.t.Helper()
	g.appendCmd("", sid, corr, state, ts)
}

// seedPCmd is seedCmd for a project: the project-scoped list needs rows that carry a project
// id, and seedCmd's never do.
func (g *rig) seedPCmd(pid, sid, corr, state, ts string) {
	g.t.Helper()
	g.appendCmd(pid, sid, corr, state, ts)
}

func (g *rig) appendCmd(pid, sid, corr, state, ts string) {
	g.t.Helper()
	p := `{"command_id":"` + corr + `","kind":"reply_permission","permission_id":"p1","state":"` + state + `"`
	if state == "FAILED" {
		p += `,"error_code":"provider_error","error_message":"boom"`
	}
	e := events.Event{TS: ts, Type: "command.transitioned", SessionID: sid, CorrelationID: corr, Payload: []byte(p + `}`)}
	if pid != "" {
		e.ProjectID = pid
	}
	if _, err := g.st.Append(ctx, nil, e); err != nil {
		g.t.Fatal(err)
	}
}

type commandsBody struct {
	AsOf      int64           `json:"as_of_seq"`
	Commands  []commands.View `json:"commands"`
	Truncated bool            `json:"truncated"`
}

// cmdList reads the list and checks the status; the envelope itself is schema-checked in
// TestSessionCommandsSchema, once protocol/openapi.yaml carries it.
func (g *rig) cmdList(sid string) (b commandsBody, raw string) {
	g.t.Helper()
	rec := g.call("GET", "/sessions/"+sid+"/commands", "")
	if rec.Code != 200 {
		g.t.Fatalf("status %d, want 200 (body %q)", rec.Code, rec.Body)
	}
	decode(g.t, rec, &b)
	if strings.Contains(rec.Body.String(), tok) {
		g.t.Fatalf("the body carries the token: %q", rec.Body)
	}
	return b, rec.Body.String()
}

func TestSessionCommands(t *testing.T) {
	g := newRig(t)
	g.seedCmd("s1", "cmd-a", "REQUESTED", "2026-01-01T00:00:00Z")  // 1
	g.seedCmd("s1", "cmd-b", "REQUESTED", "2026-01-01T00:00:01Z")  // 2
	g.seedCmd("s1", "cmd-a", "SUCCEEDED", "2026-01-01T00:00:02Z")  // 3
	g.seedCmd("s1", "cmd-c", "REQUESTED", "2026-01-01T00:00:03Z")  // 4
	g.seedCmd("s1", "cmd-c", "FAILED", "2026-01-01T00:00:04Z")     // 5
	g.seedCmd("s1", "cmd-d", "REJECTED", "2026-01-01T00:00:05Z")   // 6
	g.seedCmd("s1", "cmd-e", "DISPATCHED", "2026-01-01T00:00:06Z") // 7 open
	g.seedCmd("other", "cmd-x", "SUCCEEDED", "2026-01-01T00:00:07Z")
	b, _ := g.cmdList("s1")
	if len(b.Commands) != 5 || b.AsOf != 8 || b.Truncated {
		t.Fatalf("%d commands as_of %d truncated %v, want 5 as_of 8 not truncated", len(b.Commands), b.AsOf, b.Truncated)
	}
	byID := map[string]commands.View{}
	for _, c := range b.Commands {
		byID[c.CommandID] = c
	}
	if len(byID) != 5 || byID["cmd-x"].CommandID != "" {
		t.Fatalf("five distinct commands of s1, nothing of another session: %+v", byID)
	}
	for _, c := range b.Commands {
		if c.SessionID != "s1" || c.PermissionID != "p1" {
			t.Errorf("command %s: %+v", c.CommandID, c)
		}
	}
	// completed_at on every terminal one, error only on FAILED.
	for id, want := range map[string]commands.State{"cmd-a": commands.Succeeded, "cmd-c": commands.Failed, "cmd-d": commands.Rejected} {
		if c := byID[id]; c.State != want || c.CompletedAt == "" {
			t.Errorf("%s: state %q completed_at %q, want %q and a completed_at", id, c.State, c.CompletedAt, want)
		}
	}
	for _, id := range []string{"cmd-a", "cmd-d"} {
		if byID[id].Error != nil {
			t.Errorf("%s is %s, not FAILED, so it carries no error: %+v", id, byID[id].State, byID[id].Error)
		}
	}
	if c := byID["cmd-c"]; c.Error == nil || c.Error.Code != "provider_error" {
		t.Errorf("the FAILED command carries its error: %+v", c.Error)
	}
	if c := byID["cmd-e"]; c.State != commands.Dispatched || c.CompletedAt != "" || c.Error != nil {
		t.Errorf("an open command has no completed_at and no error: %+v", c)
	}
}

// TestSessionCommandsCreatedAtIsTheFirstRow is the regression test for the shape design
// #770 proposed (one newest row per command): commands.ViewOf sets CreatedAt to rows[0].TS
// and UpdatedAt to the newest row's, so handing it a single row makes created_at == updated_at
// for every command and a session's whole history disappears.
func TestSessionCommandsCreatedAtIsTheFirstRow(t *testing.T) {
	g := newRig(t)
	g.seedCmd("s1", "cmd-a", "REQUESTED", "2026-01-01T00:00:00Z")
	g.seedCmd("s1", "cmd-a", "DISPATCHED", "2026-01-01T00:00:05Z")
	g.seedCmd("s1", "cmd-a", "SUCCEEDED", "2026-01-01T00:00:09Z")
	b, _ := g.cmdList("s1")
	if len(b.Commands) != 1 {
		t.Fatalf("%d commands, want 1", len(b.Commands))
	}
	c := b.Commands[0]
	if c.CreatedAt != "2026-01-01T00:00:00Z" || c.UpdatedAt != "2026-01-01T00:00:09Z" || c.CompletedAt != "2026-01-01T00:00:09Z" {
		t.Fatalf("created_at %q updated_at %q completed_at %q, want the first, the newest and the newest row's ts", c.CreatedAt, c.UpdatedAt, c.CompletedAt)
	}
	if c.CreatedAt == c.UpdatedAt {
		t.Fatalf("created_at == updated_at (%q): the command was rebuilt from one row only", c.CreatedAt)
	}
}

func TestSessionCommandsOrderIsStable(t *testing.T) {
	g := newRig(t)
	for i, corr := range []string{"cmd-a", "cmd-b", "cmd-c", "cmd-d"} {
		g.seedCmd("s1", corr, "REQUESTED", fmt.Sprintf("2026-01-01T00:00:0%dZ", i))
		if i == 1 { // an open one among the terminal ones
			g.seedCmd("s1", corr, "DISPATCHED", fmt.Sprintf("2026-01-01T00:01:0%dZ", i))
		}
	}
	want := []string{"cmd-a", "cmd-b", "cmd-c", "cmd-d"}
	for range 2 {
		b, _ := g.cmdList("s1")
		got := make([]string, len(b.Commands))
		for i, c := range b.Commands {
			got[i] = c.CommandID
		}
		if !slices.Equal(got, want) {
			t.Fatalf("commands %v, want creation order %v", got, want)
		}
	}
}

func TestSessionCommandsKnownButEmpty(t *testing.T) {
	g := newRig(t)
	g.seed(3) // rows of s1 that are not command.transitioned
	b, raw := g.cmdList("s1")
	if len(b.Commands) != 0 || b.Truncated || b.AsOf != 3 {
		t.Fatalf("%d commands as_of %d truncated %v, want 0 as_of 3 not truncated", len(b.Commands), b.AsOf, b.Truncated)
	}
	if !strings.Contains(raw, `"commands":[]`) {
		t.Fatalf("a known session with no commands is an empty array, never null: %s", raw)
	}
}

func TestSessionCommandsUnknownSessionIs404(t *testing.T) {
	g := newRig(t)
	g.seed(1)
	rec := g.call("GET", "/sessions/ses_missing/commands", "")
	g.wantErr(rec, 404, "not_found")
	// the message must name the missing session: an unrouted path answers "no such route".
	if !strings.Contains(rec.Body.String(), "no such session") {
		t.Fatalf("body %q, want it to say no such session", rec.Body)
	}
}

func TestSessionCommandsNeedsTheToken(t *testing.T) {
	g := newRig(t)
	g.seed(1)
	g.wantErr(g.call("GET", "/sessions/s1/commands", "", "Authorization", ""), 401, "unauthorized")
}

func TestSessionCommandsCap(t *testing.T) {
	g := newRig(t)
	const n = 1005
	for i := range n {
		g.seedCmd("s1", fmt.Sprintf("cmd-%04d", i), "REQUESTED", "2026-01-01T00:00:00Z")
	}
	b, _ := g.cmdList("s1")
	if len(b.Commands) != 1000 || !b.Truncated {
		t.Fatalf("%d commands truncated %v, want 1000 truncated", len(b.Commands), b.Truncated)
	}
	if c := b.Commands[0]; c.CommandID != "cmd-0000" {
		t.Fatalf("the cap drops the newest commands, not the oldest: first is %s", c.CommandID)
	}
}

// TestSessionCommandsSchema: the envelope the node produces must satisfy the contract.
func TestSessionCommandsSchema(t *testing.T) {
	const open = `{"command_id":"cmd-a","kind":"reply_permission","session_id":"s1","permission_id":"p1","state":"DISPATCHED","created_at":"t0","updated_at":"t1"}`
	const done = `{"command_id":"cmd-b","kind":"reply_permission","session_id":"s1","permission_id":"p1","state":"SUCCEEDED","created_at":"t0","updated_at":"t1","completed_at":"t1"}`
	for _, tc := range []struct {
		name, body string
		ok         bool
	}{
		{"two commands", `{"as_of_seq":9,"commands":[` + open + `,` + done + `],"truncated":false}`, true},
		{"known but empty", `{"as_of_seq":0,"commands":[],"truncated":false}`, true},
		{"truncated", `{"as_of_seq":9,"commands":[` + open + `],"truncated":true}`, true},
		{"no as_of_seq", `{"commands":[],"truncated":false}`, false},
		{"no truncated", `{"as_of_seq":1,"commands":[]}`, false},
		{"commands is null", `{"as_of_seq":1,"commands":null,"truncated":false}`, false},
		{"commands is not an array", `{"as_of_seq":1,"commands":{},"truncated":false}`, false},
		{"a command without created_at", `{"as_of_seq":1,"commands":[{"command_id":"cmd-a","kind":"reply_permission","session_id":"s1","permission_id":"p1","state":"DISPATCHED","updated_at":"t1"}],"truncated":false}`, false},
		{"FAILED without its error", `{"as_of_seq":1,"commands":[{"command_id":"cmd-a","kind":"reply_permission","session_id":"s1","permission_id":"p1","state":"FAILED","created_at":"t0","updated_at":"t1","completed_at":"t1"}],"truncated":false}`, false},
		{"unknown key", `{"as_of_seq":1,"commands":[],"truncated":false,"x":1}`, false},
		{"truncated is not a boolean", `{"as_of_seq":1,"commands":[],"truncated":"yes"}`, false},
	} {
		if err := schematest.Valid(t, "CommandsResponse", []byte(tc.body)); (err == nil) != tc.ok {
			t.Errorf("%s: valid = %v, want %v (%v)", tc.name, err == nil, tc.ok, err)
		}
	}
}

// projList reads the project list and checks the status. It reuses CommandsResponse, already
// schema-checked by TestSessionCommandsSchema: both endpoints return the same envelope.
func (g *rig) projList(pid string) (b commandsBody, raw string) {
	g.t.Helper()
	rec := g.call("GET", "/projects/"+pid+"/commands", "")
	g.want(rec, 200, "CommandsResponse")
	decode(g.t, rec, &b)
	if strings.Contains(rec.Body.String(), tok) {
		g.t.Fatalf("the body carries the token: %q", rec.Body)
	}
	return b, rec.Body.String()
}

// projRig registers one project whose folder holds the fake sessions s0, s1 and s2; s9 lives in
// a sibling folder outside it. It returns the project id.
func projRig(t *testing.T) (*rig, string) {
	t.Helper()
	g := newRig(t)
	dir := mkdir(t, "proj")
	p := g.addProject(dir)
	for _, sid := range []string{"s0", "s1", "s2"} {
		g.f.AddSession(provider.Session{ID: sid, Directory: filepath.Join(dir, sid), Provider: "claude"})
	}
	g.f.AddSession(provider.Session{ID: "s9", Directory: dir + "-worktrees", Provider: "claude"})
	return g, p.ID
}

// TestProjectCommandsByMembership: every command of the project's member sessions, in creation
// order, whatever project id the provider stamped on the rows. A row stamped with the same
// provider project but whose session is outside the folder is not the project's.
func TestProjectCommandsByMembership(t *testing.T) {
	g, pid := projRig(t)
	g.seedPCmd("prj_oc", "s1", "cmd-a", "REQUESTED", "2026-01-01T00:00:00Z") // 1
	g.seedCmd("s2", "cmd-b", "REQUESTED", "2026-01-01T00:00:01Z")            // 2 another member, no stamp
	g.seedPCmd("prj_oc", "s1", "cmd-a", "SUCCEEDED", "2026-01-01T00:00:02Z") // 3
	g.seedPCmd("prj_oc", "s1", "cmd-c", "FAILED", "2026-01-01T00:00:03Z")    // 4
	g.seedCmd("s2", "cmd-b", "DISPATCHED", "2026-01-01T00:00:04Z")           // 5 open
	g.seedPCmd("prj_oc", "s9", "cmd-x", "SUCCEEDED", "2026-01-01T00:00:05Z") // 6 same stamp, outside
	g.seedCmd("s-unlisted", "cmd-n", "SUCCEEDED", "2026-01-01T00:00:06Z")    // 7 no session the provider lists
	b, _ := g.projList(pid)
	if len(b.Commands) != 3 || b.AsOf != 7 || b.Truncated {
		t.Fatalf("%d commands as_of %d truncated %v, want 3 as_of 7 not truncated", len(b.Commands), b.AsOf, b.Truncated)
	}
	got := []string{b.Commands[0].CommandID, b.Commands[1].CommandID, b.Commands[2].CommandID}
	if !slices.Equal(got, []string{"cmd-a", "cmd-b", "cmd-c"}) {
		t.Fatalf("commands %v, want creation order across both sessions [cmd-a cmd-b cmd-c]", got)
	}
	byID := map[string]commands.View{}
	for _, c := range b.Commands {
		byID[c.CommandID] = c
	}
	for id, want := range map[string]commands.State{"cmd-a": commands.Succeeded, "cmd-c": commands.Failed} {
		if c := byID[id]; c.State != want || c.CompletedAt == "" {
			t.Errorf("%s: state %q completed_at %q, want %q and a completed_at", id, c.State, c.CompletedAt, want)
		}
	}
	if c := byID["cmd-c"]; c.Error == nil || c.Error.Code != "provider_error" {
		t.Errorf("the FAILED command carries its error: %+v", c.Error)
	}
	if c := byID["cmd-b"]; c.State != commands.Dispatched || c.CompletedAt != "" || c.Error != nil {
		t.Errorf("an open command has no completed_at and no error: %+v", c)
	}
}

// TestProjectCommandsCreatedAtIsTheFirstRow: each command is rebuilt from its COMPLETE group, so
// created_at is the first row's ts and never equals updated_at.
func TestProjectCommandsCreatedAtIsTheFirstRow(t *testing.T) {
	g, pid := projRig(t)
	g.seedCmd("s1", "cmd-a", "REQUESTED", "2026-01-01T00:00:00Z")
	g.seedCmd("s1", "cmd-a", "DISPATCHED", "2026-01-01T00:00:05Z")
	g.seedCmd("s1", "cmd-a", "SUCCEEDED", "2026-01-01T00:00:09Z")
	b, _ := g.projList(pid)
	if len(b.Commands) != 1 {
		t.Fatalf("%d commands, want 1", len(b.Commands))
	}
	if c := b.Commands[0]; c.CreatedAt != "2026-01-01T00:00:00Z" || c.UpdatedAt != "2026-01-01T00:00:09Z" {
		t.Fatalf("created_at %q updated_at %q, want the first and the newest row's ts", c.CreatedAt, c.UpdatedAt)
	}
}

func TestProjectCommandsOrderIsStable(t *testing.T) {
	g, pid := projRig(t)
	for i, corr := range []string{"cmd-a", "cmd-b", "cmd-c", "cmd-d"} {
		g.seedCmd(fmt.Sprintf("s%d", i%2), corr, "REQUESTED", fmt.Sprintf("2026-01-01T00:00:0%dZ", i))
		if i == 1 { // an open one among the terminal ones
			g.seedCmd("s1", corr, "DISPATCHED", fmt.Sprintf("2026-01-01T00:01:0%dZ", i))
		}
	}
	want := []string{"cmd-a", "cmd-b", "cmd-c", "cmd-d"}
	for range 2 {
		b, _ := g.projList(pid)
		got := make([]string, len(b.Commands))
		for i, c := range b.Commands {
			got[i] = c.CommandID
		}
		if !slices.Equal(got, want) {
			t.Fatalf("commands %v, want creation order %v", got, want)
		}
	}
}

// TestProjectCommandsKnownButEmpty: a registered project with no commands, or with no member
// session at all, is 200 and an empty array, never null.
func TestProjectCommandsKnownButEmpty(t *testing.T) {
	g, pid := projRig(t)
	g.seedCmd("s9", "cmd-x", "SUCCEEDED", "2026-01-01T00:00:00Z")
	b, raw := g.projList(pid)
	if len(b.Commands) != 0 || b.Truncated || b.AsOf != 1 {
		t.Fatalf("%d commands as_of %d truncated %v, want 0 as_of 1 not truncated", len(b.Commands), b.AsOf, b.Truncated)
	}
	if !strings.Contains(raw, `"commands":[]`) {
		t.Fatalf("a project with no commands is an empty array, never null: %s", raw)
	}
	lonely := g.addProject(mkdir(t, "lonely"))
	if b, raw := g.projList(lonely.ID); len(b.Commands) != 0 || !strings.Contains(raw, `"commands":[]`) {
		t.Fatalf("a project with no session: %s", raw)
	}
}

// TestProjectCommandsUnknownProjectIs404: the id is a Tsukuru project id now. A provider's
// project id that the log carries is not one.
func TestProjectCommandsUnknownProjectIs404(t *testing.T) {
	g := newRig(t)
	g.seedPCmd("prj_oc", "s1", "cmd-a", "SUCCEEDED", "2026-01-01T00:00:00Z")
	for _, id := range []string{"prj_oc", "prj-0000000000000000"} {
		rec := g.call("GET", "/projects/"+id+"/commands", "")
		g.wantErr(rec, 404, "unknown_project")
		if !strings.Contains(rec.Body.String(), "no such project") {
			t.Fatalf("body %q, want it to say no such project", rec.Body)
		}
	}
}

func TestProjectCommandsNeedsTheToken(t *testing.T) {
	g, pid := projRig(t)
	g.seedCmd("s1", "cmd-a", "SUCCEEDED", "2026-01-01T00:00:00Z")
	g.wantErr(g.call("GET", "/projects/"+pid+"/commands", "", "Authorization", ""), 401, "unauthorized")
}

func TestProjectCommandsProviderDownIs502(t *testing.T) {
	g, pid := projRig(t)
	g.f.SessionsErr = errors.New("boom")
	g.wantErr(g.call("GET", "/projects/"+pid+"/commands", ""), 502, "provider_error")
}

func TestProjectCommandsCap(t *testing.T) {
	g, pid := projRig(t)
	const n = 1005
	for i := range n {
		g.seedCmd("s1", fmt.Sprintf("cmd-%04d", i), "REQUESTED", "2026-01-01T00:00:00Z")
	}
	b, _ := g.projList(pid)
	if len(b.Commands) != 1000 || !b.Truncated {
		t.Fatalf("%d commands truncated %v, want 1000 truncated", len(b.Commands), b.Truncated)
	}
	if c := b.Commands[0]; c.CommandID != "cmd-0000" {
		t.Fatalf("the cap drops the newest commands, not the oldest: first is %s", c.CommandID)
	}
}
