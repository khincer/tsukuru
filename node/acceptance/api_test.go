package acceptance

// End-to-end scenarios over the real HTTP+WS stack: an httptest listener serving api.New
// (the real Host/Origin/token chain and handlers) over the rig's store, service and
// backend, a real coder/websocket client, and a Run goroutine ingesting provider events.
// Every WS frame and every REST body is validated against protocol/openapi.yaml.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"tsukuru/node/internal/api"
	"tsukuru/node/internal/commands"
	"tsukuru/node/internal/events"
	"tsukuru/node/internal/provider"
	"tsukuru/node/internal/provider/fake"
	"tsukuru/node/internal/schematest"
)

const e2eTok = "e2e_0123456789abcdefghijklmnopqrstuvwxyzABCD"

// syncBuf is a log sink safe to read while the server goroutines write.
type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *syncBuf) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

// node is a rig served through the real API on a real listener.
type node struct {
	*rig
	addr string
	port int
	logs *syncBuf
	srv  *api.Server
	stop context.CancelFunc
}

// serve starts the API over r and a Run goroutine; everything is torn down at cleanup.
func serve(t *testing.T, r *rig, tune func(*api.Config)) *node {
	t.Helper()
	ts := httptest.NewUnstartedServer(nil)
	root, stop := context.WithCancel(ctx)
	ts.Config.BaseContext = func(net.Listener) context.Context { return root }
	n := &node{rig: r, addr: ts.Listener.Addr().String(), logs: &syncBuf{}, stop: stop}
	c := api.Config{Port: ts.Listener.Addr().(*net.TCPAddr).Port, Token: e2eTok, Log: slog.New(slog.NewTextHandler(n.logs, nil))}
	if tune != nil {
		tune(&c)
	}
	n.port = c.Port
	n.srv = api.New(c, r.svc, r.st, r.b.Provider())
	ts.Config.Handler = n.srv
	ts.Start()
	done := make(chan error, 1)
	go func() { done <- r.svc.Run(root, r.ch) }()
	t.Cleanup(func() { stop(); ts.Close(); n.srv.Wait(); <-done })
	return n
}

var httpc = &http.Client{Timeout: 10 * time.Second}

// req sends a request with the token and, for a body, Content-Type JSON; kv pairs override
// (key "Host" sets r.Host, an empty value removes the header). Safe off the test goroutine.
func (n *node) req(method, path, body string, kv ...string) (int, []byte, error) {
	code, _, b, err := n.reqH(method, path, body, kv...)
	return code, b, err
}

// reqH is req that also returns the response headers.
func (n *node) reqH(method, path, body string, kv ...string) (int, http.Header, []byte, error) {
	r, err := http.NewRequest(method, "http://"+n.addr+"/api/v1"+path, strings.NewReader(body))
	if err != nil {
		return 0, nil, nil, err
	}
	r.Header.Set("Authorization", "Bearer "+e2eTok)
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	for i := 0; i < len(kv); i += 2 {
		switch {
		case kv[i] == "Host":
			r.Host = kv[i+1]
		case kv[i+1] == "":
			r.Header.Del(kv[i])
		default:
			r.Header.Set(kv[i], kv[i+1])
		}
	}
	resp, err := httpc.Do(r)
	if err != nil {
		return 0, nil, nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, b, err
}

func (n *node) do(t *testing.T, method, path, body string, kv ...string) (int, []byte) {
	t.Helper()
	code, b, err := n.req(method, path, body, kv...)
	if err != nil {
		t.Fatal(err)
	}
	return code, b
}

// decode validates raw against components/schemas/<schema> and then unmarshals it into out.
func decode(t *testing.T, schema string, raw []byte, out any) {
	t.Helper()
	if err := schematest.Valid(t, schema, raw); err != nil {
		t.Fatalf("not a valid %s: %v\n%s", schema, err, raw)
	}
	if err := json.Unmarshal(raw, out); err != nil {
		t.Fatal(err)
	}
}

func (n *node) approvals(t *testing.T) (int64, []events.Approval) {
	t.Helper()
	code, b := n.do(t, "GET", "/approvals?state=pending", "")
	var out struct {
		AsOf      int64 `json:"as_of_seq"`
		Approvals []events.Approval
	}
	if code != 200 {
		t.Fatalf("GET /approvals: %d %s", code, b)
	}
	decode(t, "ApprovalsResponse", b, &out)
	return out.AsOf, out.Approvals
}

type replyResp struct {
	CommandID string `json:"command_id"`
	State     string
	Reason    string
}

// reply posts once for pid and returns the response; it is safe off the test goroutine.
func (n *node) reply(pid string) (code int, raw []byte, err error) {
	return n.req("POST", "/approvals/"+pid+"/reply", `{"reply":"once"}`)
}

func (n *node) mustReply(t *testing.T, pid string) replyResp {
	t.Helper()
	code, b, err := n.reply(pid)
	if err != nil || code != 200 {
		t.Fatalf("reply %s: %d %v %s", pid, code, err, b)
	}
	var rp replyResp
	decode(t, "ReplyResponse", b, &rp)
	return rp
}

// frame is one WS Event plus the payload fields the scenarios look at.
type fields struct {
	State        string `json:"state"`
	Reason       string `json:"reason"`
	CommandID    string `json:"command_id"`
	PermissionID string `json:"permission_id"`
	Text         string `json:"text"`
}

type frame struct {
	events.Event
	fields
}

func labels(fs []frame) (out []string) {
	for _, f := range fs {
		s := f.Type
		if f.Type == "command.transitioned" {
			s += ":" + f.State
		}
		out = append(out, s)
	}
	return
}

// stream is a WS client that checks every frame: a text frame, a valid Event, and a seq that
// is exactly the previous one + 1 (no gap, no duplicate).
type stream struct {
	t    *testing.T
	c    *websocket.Conn
	last int64
}

func (n *node) dial(t *testing.T, query string, mod ...func(*websocket.DialOptions)) (*websocket.Conn, *http.Response, error) {
	t.Helper()
	o := &websocket.DialOptions{Subprotocols: []string{"tsukuru.v1", "bearer." + e2eTok}}
	for _, m := range mod {
		m(o)
	}
	c, resp, err := websocket.Dial(ctx, "ws://"+n.addr+"/api/v1/ws"+query, o)
	if c != nil {
		c.SetReadLimit(4 << 20)
		t.Cleanup(func() { c.CloseNow() })
	}
	return c, resp, err
}

// mustDial connects from seq `from`.
func (n *node) mustDial(t *testing.T, from int64) *stream {
	t.Helper()
	c, _, err := n.dial(t, "?from_seq="+strconv.FormatInt(from, 10))
	if err != nil {
		t.Fatal(err)
	}
	return &stream{t, c, from}
}

func (s *stream) next() frame {
	s.t.Helper()
	rc, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	typ, b, err := s.c.Read(rc)
	if err != nil {
		s.t.Fatalf("after seq %d: %v", s.last, err)
	}
	if typ != websocket.MessageText {
		s.t.Fatalf("frame type %v, want text", typ)
	}
	var f frame
	decode(s.t, "Event", b, &f)
	json.Unmarshal(f.Payload, &f.fields)
	if f.Seq != s.last+1 {
		s.t.Fatalf("seq %d after %d: not contiguous", f.Seq, s.last)
	}
	s.last = f.Seq
	return f
}

// until reads frames up to and including the first one stop accepts.
func (s *stream) until(stop func(frame) bool) (out []frame) {
	s.t.Helper()
	for {
		f := s.next()
		out = append(out, f)
		if stop(f) {
			return
		}
	}
}

func typed(typ string) func(frame) bool { return func(f frame) bool { return f.Type == typ } }

func inState(f frame, id, state string) bool {
	return f.Type == "command.transitioned" && f.CommandID == id && f.State == state
}

func TestE2EApproveLoop(t *testing.T) {
	each(t, func(t *testing.T, r *rig) {
		n := serve(t, r, nil)
		ws := n.mustDial(t, 0)
		r.b.Ask("s1", "p1")
		fs := ws.until(typed("provider.permission.asked"))
		if got, want := labels(fs), happyTrail[:2]; !reflect.DeepEqual(got, want) {
			t.Fatalf("before the reply: %v, want %v", got, want)
		}
		asOf, apps := n.approvals(t)
		if len(apps) != 1 || apps[0].PermissionID != "p1" || apps[0].SessionID != "s1" || apps[0].AskedSeq != 2 || apps[0].CommandID != "" || asOf != 2 {
			t.Fatalf("approvals as_of %d: %+v", asOf, apps)
		}
		rp := n.mustReply(t, "p1")
		if !slices.Contains([]string{"ACKNOWLEDGED", "EXECUTING", "SUCCEEDED"}, rp.State) || rp.CommandID == "" {
			t.Fatalf("reply answered %+v, want the winner's state at response time", rp)
		}
		fs = ws.until(func(f frame) bool { return inState(f, rp.CommandID, "SUCCEEDED") }) // SUCCEEDED is seen here, not in the reply
		if got, want := labels(fs), happyTrail[2:]; !reflect.DeepEqual(got, want) {
			t.Fatalf("after the reply: %v, want %v", got, want)
		}
		for _, f := range fs {
			if f.Type == "command.transitioned" && f.CommandID != rp.CommandID {
				t.Fatalf("a foreign command in the trail: %+v", f.fields)
			}
		}
		if _, apps := n.approvals(t); len(apps) != 0 || r.b.Replies() != 1 {
			t.Fatalf("after SUCCEEDED: approvals %+v, replies %d", apps, r.b.Replies())
		}
	})
}

// A client that saw seq k reconnects with from_seq=k while appends land before and during
// the catch-up: it gets exactly k+1..head, each once (stream.next checks every seq).
func TestE2EResume(t *testing.T) {
	each(t, func(t *testing.T, r *rig) {
		n := serve(t, r, nil)
		first := n.mustDial(t, 0)
		r.b.Ask("s1", "p1")
		first.until(func(f frame) bool { return f.Seq == 2 })
		first.c.Close(websocket.StatusNormalClosure, "")
		const k = 2
		r.b.Ask("s1", "p2") // appended while disconnected
		r.until("p2 ingested", func() bool { return r.count("provider.permission.asked") == 2 })
		var asker sync.WaitGroup
		asker.Add(1)
		go func() { // appended during the reconnect and after it
			defer asker.Done()
			for i := 3; i <= 6; i++ {
				r.b.Ask("s1", fmt.Sprintf("p%d", i))
			}
		}()
		again := n.mustDial(t, k)
		asker.Wait()
		r.until("every ask ingested", func() bool { return r.count("provider.permission.asked") == 6 })
		head, err := r.st.Head(ctx)
		if err != nil {
			t.Fatal(err)
		}
		fs := again.until(func(f frame) bool { return f.Seq == head })
		if int64(len(fs)) != head-k || fs[0].Seq != k+1 {
			t.Fatalf("got %d frames from seq %d, want %d from %d", len(fs), fs[0].Seq, head-k, k+1)
		}
		asked := map[string]int{}
		for _, f := range fs {
			if f.Type == "provider.permission.asked" {
				asked[f.PermissionID]++
			}
		}
		if !reflect.DeepEqual(asked, map[string]int{"p2": 1, "p3": 1, "p4": 1, "p5": 1, "p6": 1}) {
			t.Fatalf("asked events after the resume: %v", asked)
		}
	})
}

// Two replies race: one wins, the other is REJECTED already_resolved (both 200), the WS shows
// the winner SUCCEEDED, and the provider got exactly one reply.
func TestE2EConcurrentReplies(t *testing.T) {
	each(t, func(t *testing.T, r *rig) {
		n := serve(t, r, nil)
		ws := n.mustDial(t, 0)
		r.b.Ask("s1", "p1")
		ws.until(typed("provider.permission.asked"))
		type res struct {
			code int
			raw  []byte
			err  error
		}
		out, start := make(chan res, 2), make(chan struct{})
		for i := 0; i < 2; i++ {
			go func() {
				<-start
				code, raw, err := n.reply("p1")
				out <- res{code, raw, err}
			}()
		}
		close(start)
		var winner, loser replyResp
		for i := 0; i < 2; i++ {
			got := <-out
			if got.err != nil || got.code != 200 {
				t.Fatalf("reply: %d %v %s", got.code, got.err, got.raw)
			}
			var rp replyResp
			decode(t, "ReplyResponse", got.raw, &rp)
			if rp.State == "REJECTED" {
				loser = rp
			} else {
				winner = rp
			}
		}
		if winner.CommandID == "" || loser.CommandID == "" || loser.Reason != "already_resolved" || winner.CommandID == loser.CommandID {
			t.Fatalf("want one winner and one already_resolved loser, got winner %+v loser %+v", winner, loser)
		}
		var won, lost bool
		ws.until(func(f frame) bool {
			won = won || inState(f, winner.CommandID, "SUCCEEDED")
			lost = lost || inState(f, loser.CommandID, "REJECTED")
			if f.Type == "command.transitioned" && f.State == "SUCCEEDED" && f.CommandID != winner.CommandID {
				t.Fatalf("the loser's command succeeded: %+v", f.fields)
			}
			return won && lost
		})
		if r.b.Replies() != 1 {
			t.Fatalf("the provider got %d replies, want exactly 1", r.b.Replies())
		}
	})
}

// A session with a pending approval is aborted: the WS shows node.abort, then the provider's
// error, idle and replied, and the approval is gone. (A stub abort also rejects the pending
// permission, so Replies() is not asserted here.)
func TestE2EAbort(t *testing.T) {
	each(t, func(t *testing.T, r *rig) {
		n := serve(t, r, nil)
		ws := n.mustDial(t, 0)
		r.b.Ask("s1", "p1")
		ws.until(typed("provider.permission.asked"))
		if code, b := n.do(t, "POST", "/sessions/s1/abort", "{}"); code != 204 || len(b) != 0 {
			t.Fatalf("abort: %d %q, want 204 with no body", code, b)
		}
		fs := ws.until(func(f frame) bool { return f.Type == "provider.permission.replied" && f.PermissionID == "p1" })
		var want = []string{"node.abort", "provider.session.error", "provider.session.status", "provider.permission.replied"}
		var got []string
		for _, l := range labels(fs) {
			if slices.Contains(want, l) && !slices.Contains(got, l) {
				got = append(got, l)
			}
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("abort trail %v, want %v in this order", labels(fs), want)
		}
		if _, apps := n.approvals(t); len(apps) != 0 {
			t.Fatalf("approvals after the abort: %+v", apps)
		}
	})
}

// With a command open (the fake's reply releases nothing, so it stays ACKNOWLEDGED) abort
// records node.abort, then cancels it citing that row; the provider's late session.error
// changes no command.
func TestE2EAbortCancelsOpenCommand(t *testing.T) {
	r := newRig(t)
	r.fk.OnReply = func(c fake.Call) ([]provider.Event, error) { return nil, nil }
	n := serve(t, r, nil)
	ws := n.mustDial(t, 0)
	r.b.Ask("s1", "p1")
	ws.until(typed("provider.permission.asked"))
	if rp := n.mustReply(t, "p1"); rp.State != "ACKNOWLEDGED" {
		t.Fatalf("setup: reply state %q, want ACKNOWLEDGED", rp.State)
	}
	if code, _ := n.do(t, "POST", "/sessions/s1/abort", "{}"); code != 204 {
		t.Fatalf("abort: %d", code)
	}
	fs := ws.until(typed("provider.session.status")) // the abort's idle: the last event of this abort
	want := []string{"command.transitioned:REQUESTED", "command.transitioned:ACCEPTED", "command.transitioned:DISPATCHED",
		"command.transitioned:ACKNOWLEDGED", "node.abort", "command.transitioned:CANCELLED", "provider.session.error", "provider.session.status"}
	if got := labels(fs); !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %v\nwant %v", got, want)
	}
	if fs[5].Reason != "aborted" {
		t.Fatalf("CANCELLED reason %q, want aborted", fs[5].Reason)
	}
	if fs[5].CausationID != fs[4].Seq {
		t.Fatalf("CANCELLED cites seq %d, want the node.abort row, seq %d", fs[5].CausationID, fs[4].Seq)
	}
	// CANCELLED with no recorded reply settles nothing: still listed, so it can be retried
	if _, apps := n.approvals(t); len(apps) != 1 || apps[0].PermissionID != "p1" || apps[0].CommandState != "CANCELLED" {
		t.Fatalf("approvals after the abort: %+v", apps)
	}
	if got := r.trail(); !reflect.DeepEqual(got[len(got)-4:], want[4:]) {
		t.Fatalf("a late event changed the trail: %v", got)
	}
}

// Two open approval commands on one session: one abort records node.abort and cancels both,
// each citing it, and both stay listed (retryable), where the old newest-only routing
// cancelled one.
func TestE2EAbortCancelsAllOpenCommands(t *testing.T) {
	r := newRig(t)
	r.fk.OnReply = func(c fake.Call) ([]provider.Event, error) { return nil, nil }
	n := serve(t, r, nil)
	ws := n.mustDial(t, 0)
	for _, pid := range []string{"p1", "p2"} {
		r.b.Ask("s1", pid)
		ws.until(func(f frame) bool { return f.Type == "provider.permission.asked" && f.PermissionID == pid })
		if rp := n.mustReply(t, pid); rp.State != "ACKNOWLEDGED" {
			t.Fatalf("setup: reply %s state %q, want ACKNOWLEDGED", pid, rp.State)
		}
	}
	if code, _ := n.do(t, "POST", "/sessions/s1/abort", "{}"); code != 204 {
		t.Fatalf("abort: %d", code)
	}
	fs := ws.until(typed("provider.session.status")) // the abort's idle: the last event of this abort
	got := labels(fs)
	want := []string{"node.abort", "command.transitioned:CANCELLED", "command.transitioned:CANCELLED", "provider.session.error", "provider.session.status"}
	if len(got) < len(want) || !reflect.DeepEqual(got[len(got)-len(want):], want) {
		t.Fatalf("got %v\nwant it to end with %v", got, want)
	}
	tail := fs[len(fs)-len(want):]
	for _, c := range tail[1:3] {
		if c.CausationID != tail[0].Seq {
			t.Fatalf("CANCELLED seq %d cites %d, want the node.abort row, seq %d", c.Seq, c.CausationID, tail[0].Seq)
		}
	}
	if _, apps := n.approvals(t); len(apps) != 2 || apps[0].CommandState != "CANCELLED" || apps[1].CommandState != "CANCELLED" {
		t.Fatalf("approvals after the abort: %+v, want both CANCELLED", apps)
	}
}

func TestE2EPrompt(t *testing.T) {
	each(t, func(t *testing.T, r *rig) {
		n := serve(t, r, nil)
		ws := n.mustDial(t, 0)
		const text = "  say \"héllo\"\n\tand stop\n" // edge whitespace must survive verbatim
		in, _ := json.Marshal(map[string]string{"text": text})
		if code, b := n.do(t, "POST", "/sessions/s1/prompt", string(in)); code != 202 || len(b) != 0 {
			t.Fatalf("prompt: %d %q, want 202 with no body", code, b)
		}
		fs := ws.until(typed("node.prompt"))
		if f := fs[len(fs)-1]; f.Text != text || f.SessionID != "s1" {
			t.Fatalf("node.prompt %+v", f)
		}
		if r.b.Prompts() != 1 {
			t.Fatalf("the provider got %d prompts, want 1", r.b.Prompts())
		}
		if _, ok := r.b.(fakeBackend); ok { // the fake's default OnPrompt: a run that asks
			ws.until(typed("provider.permission.asked"))
			if _, apps := n.approvals(t); len(apps) != 1 || apps[0].PermissionID != "p-1" {
				t.Fatalf("approvals after a prompt: %+v", apps)
			}
		}
	})
}

// GET /sessions lists what the backend reports (through the real adapter on the stub), each
// with the status the log knows: unknown until the session shows up in an event.
func TestE2ESessions(t *testing.T) {
	each(t, func(t *testing.T, r *rig) {
		n := serve(t, r, nil)
		r.b.Seed("s1")
		r.b.Seed("s2")
		list := func() (asOf int64, got [][2]string) {
			t.Helper()
			code, b := n.do(t, "GET", "/sessions", "")
			var out struct {
				AsOf     int64 `json:"as_of_seq"`
				Sessions []struct{ ID, Title, Status string }
			}
			if code != 200 {
				t.Fatalf("GET /sessions: %d %s", code, b)
			}
			decode(t, "SessionsResponse", b, &out)
			for _, s := range out.Sessions {
				if s.Title == "" {
					t.Fatalf("session %+v has no title", s)
				}
				got = append(got, [2]string{s.ID, s.Status})
			}
			return out.AsOf, got
		}
		if asOf, got := list(); asOf != 0 || !reflect.DeepEqual(got, [][2]string{{"s1", "unknown"}, {"s2", "unknown"}}) {
			t.Fatalf("before any event: as_of %d, %v", asOf, got)
		}
		ws := n.mustDial(t, 0)
		r.b.Ask("s1", "p1")
		fs := ws.until(typed("provider.permission.asked"))
		if asOf, got := list(); asOf != fs[len(fs)-1].Seq || !reflect.DeepEqual(got, [][2]string{{"s1", "busy"}, {"s2", "unknown"}}) {
			t.Fatalf("after the ask: as_of %d, %v", asOf, got)
		}
	})
}

// traceBody is a GET /commands/{id} body.
type traceBody struct {
	Command  commands.View  `json:"command"`
	Events   []events.Event `json:"events"`
	CausedBy []events.Event `json:"caused_by"`
}

// trace reads a command's trace over HTTP. The body must validate as a CommandTrace, every
// element of events and caused_by as an Event, and the view must show completed_at exactly
// when the state is terminal and error exactly when it is FAILED.
func (n *node) trace(t *testing.T, id string) (b traceBody) {
	t.Helper()
	code, raw := n.do(t, "GET", "/commands/"+id, "")
	if code != 200 {
		t.Fatalf("GET /commands/%s: %d %s", id, code, raw)
	}
	decode(t, "CommandTrace", raw, &b)
	var parts struct {
		Command  map[string]json.RawMessage `json:"command"`
		Events   []json.RawMessage          `json:"events"`
		CausedBy []json.RawMessage          `json:"caused_by"`
	}
	if err := json.Unmarshal(raw, &parts); err != nil {
		t.Fatal(err)
	}
	for _, el := range append(parts.Events, parts.CausedBy...) {
		if err := schematest.Valid(t, "Event", el); err != nil {
			t.Fatalf("not a valid Event: %v\n%s", err, el)
		}
	}
	terminal := slices.Contains([]commands.State{commands.Succeeded, commands.Failed, commands.Rejected, commands.Cancelled}, b.Command.State)
	if _, done := parts.Command["completed_at"]; done != terminal {
		t.Fatalf("state %s but completed_at present=%v: %s", b.Command.State, done, raw)
	}
	if _, bad := parts.Command["error"]; bad != (b.Command.State == commands.Failed) {
		t.Fatalf("state %s but error present=%v: %s", b.Command.State, bad, raw)
	}
	return b
}

func seqsOf(evs []events.Event) (out []int64) {
	for _, e := range evs {
		out = append(out, e.Seq)
	}
	return out
}

// ownAndCauses is what the WS stream says about a command: the seqs of its rows, and the distinct
// seqs of the other rows they cite, ascending.
func ownAndCauses(fs []frame, id string) (own, causes []int64) {
	isOwn := map[int64]bool{}
	for _, f := range fs {
		if f.Type == "command.transitioned" && f.CorrelationID == id {
			own, isOwn[f.Seq] = append(own, f.Seq), true
		}
	}
	for _, f := range fs {
		if c := f.CausationID; isOwn[f.Seq] && c != 0 && !isOwn[c] && !slices.Contains(causes, c) {
			causes = append(causes, c)
		}
	}
	slices.Sort(causes)
	return own, causes
}

// A SUCCEEDED and a FAILED command are traced over the real HTTP stack and checked against the
// WS frames of the same log; an operation id is never a command.
func TestE2ECommandTrace(t *testing.T) {
	each(t, func(t *testing.T, r *rig) {
		n := serve(t, r, nil)
		ws := n.mustDial(t, 0)
		var seen []frame
		read := func(stop func(frame) bool) { seen = append(seen, ws.until(stop)...) }
		asked := func(pid string) func(frame) bool {
			return func(f frame) bool { return f.Type == "provider.permission.asked" && f.PermissionID == pid }
		}
		r.b.Ask("s1", "p1")
		read(asked("p1"))
		ok := n.mustReply(t, "p1").CommandID
		read(func(f frame) bool { return inState(f, ok, "SUCCEEDED") })
		r.b.FailReplies(500)
		r.b.Ask("s1", "p2")
		read(asked("p2"))
		bad := n.mustReply(t, "p2").CommandID
		read(func(f frame) bool { return inState(f, bad, "FAILED") })

		for _, tc := range []struct {
			id    string
			state commands.State
			cites []string // types of rows the command's own rows cite
		}{
			{ok, commands.Succeeded, []string{"provider.permission.asked", "provider.permission.replied", "provider.session.status"}},
			{bad, commands.Failed, []string{"provider.permission.asked"}},
		} {
			b := n.trace(t, tc.id)
			own, causes := ownAndCauses(seen, tc.id)
			if c := b.Command; c.CommandID != tc.id || c.State != tc.state || c.Kind != "reply_permission" || c.SessionID != "s1" || c.CompletedAt == "" {
				t.Fatalf("command %+v, want %s", c, tc.state)
			}
			if tc.state == commands.Failed && (b.Command.Error == nil || b.Command.Error.Code != "provider_error" || b.Command.Error.Message == "") {
				t.Fatalf("a FAILED command shows its error: %+v", b.Command)
			}
			if len(own) == 0 || !slices.Equal(seqsOf(b.Events), own) || !slices.Equal(seqsOf(b.CausedBy), causes) {
				t.Fatalf("events %v caused_by %v, want the WS stream's own rows %v and causes %v", seqsOf(b.Events), seqsOf(b.CausedBy), own, causes)
			}
			var got []string
			for _, c := range b.CausedBy {
				if c.Type == "command.transitioned" && c.CorrelationID == tc.id {
					t.Fatalf("caused_by holds the command's own row %+v", c)
				}
				got = append(got, c.Type)
			}
			slices.Sort(got)
			if want := slices.Sorted(slices.Values(tc.cites)); !slices.Equal(got, want) {
				t.Fatalf("caused_by types %v, want %v", got, want)
			}
		}

		// an operation id is not a command: the same bytes as an id that never existed
		in, _ := json.Marshal(map[string]string{"text": "hi"})
		if code, b := n.do(t, "POST", "/sessions/s1/prompt", string(in)); code != 202 {
			t.Fatalf("prompt: %d %s", code, b)
		}
		var op string
		read(func(f frame) bool {
			if f.Type == "node.prompt" {
				op = f.CorrelationID
			}
			return op != ""
		})
		if !strings.HasPrefix(op, "op-") {
			t.Fatalf("node.prompt correlation_id %q, want an op- id", op)
		}
		unknownCode, unknown := n.do(t, "GET", "/commands/cmd-0000000000000000", "")
		code, b := n.do(t, "GET", "/commands/"+op, "")
		var e struct{ Error struct{ Code string } }
		decode(t, "Error", b, &e)
		if code != 404 || unknownCode != 404 || e.Error.Code != "unknown_command" || !bytes.Equal(b, unknown) {
			t.Fatalf("GET /commands/%s: %d %s, want the unknown id's 404 %d %s", op, code, b, unknownCode, unknown)
		}
		// ...yet the events of that operation are one filter away
		code, b = n.do(t, "GET", "/events?correlation_id="+op, "")
		var page struct{ Events []events.Event }
		if code != 200 {
			t.Fatalf("GET /events?correlation_id=%s: %d %s", op, code, b)
		}
		decode(t, "EventsResponse", b, &page)
		if len(page.Events) != 1 || page.Events[0].Type != "node.prompt" || page.Events[0].CorrelationID != op {
			t.Fatalf("events of %s: %+v, want its node.prompt row", op, page.Events)
		}
	})
}

// An open command (the fake's reply releases nothing) has no completed_at and no error; trace()
// checks both on the raw JSON.
func TestE2ECommandTraceOpen(t *testing.T) {
	r := newRig(t)
	r.fk.OnReply = func(fake.Call) ([]provider.Event, error) { return nil, nil }
	n := serve(t, r, nil)
	ws := n.mustDial(t, 0)
	r.b.Ask("s1", "p1")
	ws.until(typed("provider.permission.asked"))
	id := n.mustReply(t, "p1").CommandID
	if b := n.trace(t, id); b.Command.State != commands.Acknowledged || b.Command.UpdatedAt == "" || len(b.Events) != 4 {
		t.Fatalf("open command %+v with %d events, want ACKNOWLEDGED after 4 rows", b.Command, len(b.Events))
	}
}

// rawUpgrade sends a WS upgrade GET by hand (Host, optional Origin, the token in the
// subprotocol) and returns the status line's code.
func (n *node) rawUpgrade(t *testing.T, host, origin string) int {
	t.Helper()
	c, err := net.DialTimeout("tcp", n.addr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	h := "Origin: " + origin + "\r\n"
	if origin == "" {
		h = ""
	}
	fmt.Fprintf(c, "GET /api/v1/ws HTTP/1.1\r\nHost: %s\r\n%sUpgrade: websocket\r\nConnection: Upgrade\r\n"+
		"Sec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Protocol: tsukuru.v1, bearer.%s\r\n\r\n", host, h, e2eTok)
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode
}

func TestE2ESecurity(t *testing.T) {
	each(t, func(t *testing.T, r *rig) {
		n := serve(t, r, nil)
		p := strconv.Itoa(n.port)
		evil := "evil.com:" + p
		// a real command id, so that a 404 can never stand in for a rejection on its route
		r.b.Ask("s1", "p1")
		r.until("the ask ingested", func() bool { return r.count("provider.permission.asked") == 1 })
		cmd := "/commands/" + n.mustReply(t, "p1").CommandID
		for _, tc := range []struct {
			name, path string
			kv         []string
			want       int
			code       string
		}{
			{"command: no token", cmd, []string{"Authorization", ""}, 401, "unauthorized"},
			{"command: token only in the query", cmd + "?token=" + e2eTok, []string{"Authorization", ""}, 401, "unauthorized"},
			{"command: bad origin", cmd, []string{"Origin", "http://evil.com"}, 403, "origin_forbidden"},
			{"command: rebinding Host", cmd, []string{"Host", evil}, 403, "host_forbidden"},
			{"command: rebinding Host and Origin", cmd, []string{"Host", evil, "Origin", "http://evil.com:" + p}, 403, "host_forbidden"},
			{"command: the token and no Origin", cmd, nil, 200, ""},
			{"command: own Origin with the token", cmd, []string{"Origin", "http://127.0.0.1:" + p}, 200, ""},
			{"command: unknown id with the token", "/commands/cmd-0000000000000000", nil, 404, "unknown_command"},
			{"command: malformed id with the token", "/commands/x", nil, 404, "unknown_command"},
			{"no token", "/approvals", []string{"Authorization", ""}, 401, "unauthorized"},
			{"token only in the query", "/approvals?token=" + e2eTok, []string{"Authorization", ""}, 401, "unauthorized"},
			{"bad origin", "/approvals", []string{"Origin", "http://evil.com"}, 403, "origin_forbidden"},
			{"rebinding: Host and Origin evil.com with a valid token", "/approvals", []string{"Host", evil, "Origin", "http://evil.com:" + p}, 403, "host_forbidden"},
			{"tailnet Host without TSUKURU_PUBLIC_URL", "/approvals", []string{"Host", "box.ts.net"}, 403, "host_forbidden"},
			{"rebinding on a POST", "/sessions/s1/abort", []string{"Host", evil}, 403, "host_forbidden"},
			{"no Origin with the token", "/approvals", nil, 200, ""},
			{"own Origin with the token", "/approvals", []string{"Origin", "http://127.0.0.1:" + p}, 200, ""},
		} {
			t.Run("REST/"+tc.name, func(t *testing.T) {
				method, body := "GET", ""
				if strings.HasSuffix(tc.path, "/abort") {
					method, body = "POST", "{}"
				}
				code, h, b, err := n.reqH(method, tc.path, body, tc.kv...)
				if err != nil {
					t.Fatal(err)
				}
				if code != tc.want {
					t.Fatalf("status %d, want %d (%s)", code, tc.want, b)
				}
				for k := range h { // no CORS: no other origin may ever be told it can read this
					if strings.HasPrefix(strings.ToLower(k), "access-control-") {
						t.Fatalf("%d carries %s", code, k)
					}
				}
				if strings.Contains(string(b), e2eTok) {
					t.Fatalf("body carries the token: %s", b)
				}
				if tc.want == 200 && strings.HasPrefix(tc.path, "/commands/") {
					decode(t, "CommandTrace", b, &traceBody{})
				}
				if tc.want >= 400 {
					var e struct{ Error struct{ Code string } }
					decode(t, "Error", b, &e)
					if e.Error.Code != tc.code || strings.Contains(string(b), e2eTok) {
						t.Fatalf("body %s, want code %q and no token", b, tc.code)
					}
				}
			})
		}
		only := func(sp ...string) func(*websocket.DialOptions) {
			return func(o *websocket.DialOptions) { o.Subprotocols = sp }
		}
		for _, tc := range []struct {
			name, query string
			mod         func(*websocket.DialOptions)
			want        int
		}{
			{"no token", "", only("tsukuru.v1"), 401},
			{"token only in the query", "?token=" + e2eTok, only("tsukuru.v1"), 401},
			{"bad origin", "", func(o *websocket.DialOptions) { o.HTTPHeader = http.Header{"Origin": {"http://evil.com"}} }, 403},
			{"rebinding Host", "", func(o *websocket.DialOptions) {
				o.Host = evil
				o.HTTPHeader = http.Header{"Origin": {"http://evil.com:" + p}}
			}, 403},
			{"rebinding Host alone, no Origin", "", func(o *websocket.DialOptions) { o.Host = evil }, 403},
			{"no Origin with the token", "", nil, 101},
		} {
			t.Run("WS/"+tc.name, func(t *testing.T) {
				var mod []func(*websocket.DialOptions)
				if tc.mod != nil {
					mod = append(mod, tc.mod)
				}
				c, resp, err := n.dial(t, tc.query, mod...)
				if resp == nil || resp.StatusCode != tc.want || (err == nil) != (tc.want == 101) {
					t.Fatalf("resp %v err %v, want %d", resp, err, tc.want)
				}
				if tc.want == 101 { // only tsukuru.v1 is echoed, never the bearer entry
					if got := resp.Header.Get("Sec-WebSocket-Protocol"); got != "tsukuru.v1" || c.Subprotocol() != "tsukuru.v1" {
						t.Fatalf("echoed subprotocol %q / %q, want exactly tsukuru.v1", got, c.Subprotocol())
					}
				}
			})
		}
		t.Run("WS/raw upgrade", func(t *testing.T) {
			if got := n.rawUpgrade(t, evil, "http://evil.com:"+p); got != 403 {
				t.Fatalf("rebinding upgrade: %d, want 403", got)
			}
			if got := n.rawUpgrade(t, evil, ""); got != 403 { // the Host check stands on its own, without a bad Origin
				t.Fatalf("rebinding upgrade without an Origin: %d, want 403", got)
			}
			if got := n.rawUpgrade(t, n.addr, ""); got != 101 { // the same request with our own Host is well-formed
				t.Fatalf("control upgrade: %d, want 101", got)
			}
		})
		// a WS request is logged when its handler ends; the ones above are all closed by now
		r.until("the WS upgrades logged", func() bool { return strings.Contains(n.logs.String(), "status=101") })
		log := n.logs.String()
		if strings.Contains(log, e2eTok) || strings.Contains(log, "bearer.") || !strings.Contains(log, "path=/api/v1/ws") || !strings.Contains(log, "status=403") {
			t.Fatalf("log must show the requests and never the token or a bearer subprotocol:\n%s", log)
		}
	})
}

// A client that never reads is dropped after the write timeout while a second client keeps
// receiving every event, in order, including those appended after the drop. The events go
// straight through the store: the fake would panic past its 64 buffered events. The library
// drops the socket when a write deadline passes, so the slow client sees a read error, not a
// close frame. The write timeout is far above any scheduling stall of the test's own reader
// (the fast client pauses 500ms mid-stream and must survive it): a tight timeout dropped the
// fast client too, under -race, whenever its reader fell behind by more than the timeout.
func TestE2ESlowConsumer(t *testing.T) {
	r := newRig(t)
	n := serve(t, r, func(c *api.Config) { c.WriteTimeout = 2 * time.Second })
	slow := n.mustDial(t, 0) // never reads
	fast := n.mustDial(t, 0)
	const total = 1000
	text, _ := json.Marshal(map[string]string{"session_id": "s1", "text": strings.Repeat("x", 16<<10)})
	appendOne := func() error {
		_, err := r.st.Append(ctx, nil, events.Event{TS: "t", Type: "node.prompt", SessionID: "s1", Payload: text})
		return err
	}
	appended := make(chan error, 1)
	go func() {
		for i := 0; i < total; i++ {
			if err := appendOne(); err != nil {
				appended <- err
				return
			}
		}
		appended <- nil
	}()
	for i := 0; i < total; i++ {
		fast.next()
		if i == 900 {
			time.Sleep(500 * time.Millisecond) // a reader hiccup (GC, -race, a loaded CI) must not look like a slow consumer
		}
	}
	if err := <-appended; err != nil {
		t.Fatal(err)
	}
	r.until("the slow consumer to be dropped", func() bool { return strings.Contains(n.logs.String(), "slow consumer") })
	read := 0 // what the kernel buffers held, then the connection is dead
	for {
		rc, cancel := context.WithTimeout(ctx, 5*time.Second)
		_, _, err := slow.c.Read(rc)
		cancel()
		if err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				t.Fatal("the slow client's connection is still open")
			}
			break
		}
		read++
	}
	if read >= total {
		t.Fatalf("the slow client received all %d events", read)
	}
	if err := appendOne(); err != nil { // the healthy client is unaffected by the drop
		t.Fatal(err)
	}
	if f := fast.next(); f.Seq != total+1 {
		t.Fatalf("after the drop: seq %d, want %d", f.Seq, total+1)
	}
}

// keyOf is the idempotency_key of an event payload ("" when it has none).
func keyOf(payload json.RawMessage) string {
	var p struct {
		Key string `json:"idempotency_key"`
	}
	json.Unmarshal(payload, &p)
	return p.Key
}

// firstRowsOnly: in the whole log only an operation's first row (REQUESTED, node.prompt,
// node.abort) carries an idempotency_key, and no key is carried twice. Returns the key holders.
func firstRowsOnly(t *testing.T, r *rig) (holders []events.Event) {
	t.Helper()
	seen := map[string]int64{}
	for _, e := range r.all() {
		k := keyOf(e.Payload)
		if k == "" {
			continue
		}
		first := e.Type == "node.prompt" || e.Type == "node.abort" || (e.Type == "command.transitioned" && r.payload(e).State == "REQUESTED")
		if !first {
			t.Fatalf("seq %d %s carries idempotency_key %q: only an operation's first row may", e.Seq, e.Type, k)
		}
		if prev, dup := seen[k]; dup {
			t.Fatalf("key %q on seq %d and %d", k, prev, e.Seq)
		}
		seen[k] = e.Seq
		holders = append(holders, e)
	}
	return holders
}

// A keyed approval over HTTP, its replay (also against a fresh Service over the same log), a
// conflicting reuse, the key in the stream, /events and the trace but never in the command view,
// and only the REQUESTED row carrying it, on both backends.
func TestE2EIdempotentReply(t *testing.T) {
	const key = "e2e-key-1"
	each(t, func(t *testing.T, r *rig) {
		n := serve(t, r, nil)
		ws := n.mustDial(t, 0)
		var seen []frame
		read := func(stop func(frame) bool) { seen = append(seen, ws.until(stop)...) }
		r.b.Ask("s1", "p1")
		read(typed("provider.permission.asked"))

		post := func(n *node, reply string, hdr ...string) (int, http.Header, []byte) {
			t.Helper()
			code, h, b, err := n.reqH("POST", "/approvals/p1/reply", `{"reply":"`+reply+`"}`, hdr...)
			if err != nil {
				t.Fatal(err)
			}
			return code, h, b
		}
		code, h, b := post(n, "once", "Idempotency-Key", key)
		var first replyResp
		if code != 200 {
			t.Fatalf("keyed reply: %d %s", code, b)
		}
		decode(t, "ReplyResponse", b, &first)
		if _, has := h["Idempotency-Replayed"]; has {
			t.Fatalf("the first call carries Idempotency-Replayed: %q", h)
		}
		read(func(f frame) bool { return inState(f, first.CommandID, "SUCCEEDED") })

		// the stream carries the key on the REQUESTED frame and no other
		for _, f := range seen {
			if got, want := keyOf(f.Payload), map[bool]string{true: key}[f.Type == "command.transitioned" && f.State == "REQUESTED"]; got != want {
				t.Fatalf("frame seq %d %s %s: key %q, want %q", f.Seq, f.Type, f.State, got, want)
			}
		}

		// replay: same command, the state now, the header, no new row, no new provider call
		head := r.all()[len(r.all())-1].Seq
		code, h, b = post(n, "once", "Idempotency-Key", key)
		var again replyResp
		decode(t, "ReplyResponse", b, &again)
		if code != 200 || h.Get("Idempotency-Replayed") != "true" || again.CommandID != first.CommandID || again.State != "SUCCEEDED" {
			t.Fatalf("replay: %d %q %+v, want 200 true and %s SUCCEEDED", code, h, again, first.CommandID)
		}
		// the same over a fresh Service on the same log (a restart): the key lives in the log
		n.stop()
		r2 := *r
		r2.svc = commands.New(r.st, r.b.Provider(), func() time.Time { return time.Unix(0, 0) })
		n2 := serve(t, &r2, nil)
		code, h, b = post(n2, "once", "Idempotency-Key", key)
		decode(t, "ReplyResponse", b, &again)
		if code != 200 || h.Get("Idempotency-Replayed") != "true" || again.CommandID != first.CommandID {
			t.Fatalf("replay after restart: %d %q %+v", code, h, again)
		}
		// a different request under the same key is refused and writes nothing
		code, h, b = post(n2, "reject", "Idempotency-Key", key)
		var e struct {
			Error struct{ Code, Message string }
		}
		decode(t, "Error", b, &e)
		if code != 422 || e.Error.Code != "idempotency_key_reused" || h.Get("Idempotency-Replayed") != "" || strings.Contains(string(b), key) {
			t.Fatalf("conflict: %d %q %s", code, h, b)
		}
		if after := r.all(); after[len(after)-1].Seq != head || r.b.Replies() != 1 {
			t.Fatalf("replays and the 422 must write nothing and call nothing: head %d -> %d, replies %d", head, after[len(after)-1].Seq, r.b.Replies())
		}

		// /events and the trace show the key on the first row; the command view never does
		code, b = n2.do(t, "GET", "/events?correlation_id="+first.CommandID, "")
		var page struct{ Events []events.Event }
		if code != 200 {
			t.Fatalf("GET /events: %d %s", code, b)
		}
		decode(t, "EventsResponse", b, &page)
		if len(page.Events) == 0 || keyOf(page.Events[0].Payload) != key {
			t.Fatalf("/events REQUESTED row: %+v", page.Events)
		}
		tr := n2.trace(t, first.CommandID)
		if len(tr.Events) == 0 || keyOf(tr.Events[0].Payload) != key {
			t.Fatalf("trace events[0]: %+v", tr.Events)
		}
		if v, _ := json.Marshal(tr.Command); strings.Contains(string(v), key) || strings.Contains(string(v), "idempotency") {
			t.Fatalf("the command view exposes the key: %s", v)
		}
		if hs := firstRowsOnly(t, r); len(hs) != 1 || hs[0].CorrelationID != first.CommandID {
			t.Fatalf("key holders %+v, want exactly the REQUESTED row of %s", hs, first.CommandID)
		}
	})
}

// A keyed prompt and a keyed abort over HTTP and their replays: 202 / 204 with the header, no new
// row, no second provider call, a command opened after the abort left alone, keys visible in
// /events, and only node.prompt / node.abort carrying them, on both backends. A header set after
// the status line is lost on a real connection; only this test sees that.
func TestE2EIdempotentPromptAbort(t *testing.T) {
	const pk, ak = "e2e-prompt-1", "e2e-abort-1"
	each(t, func(t *testing.T, r *rig) {
		n := serve(t, r, nil)
		ws := n.mustDial(t, 0)
		post := func(path, body, key string) (int, http.Header, []byte) {
			t.Helper()
			code, h, b, err := n.reqH("POST", path, body, "Idempotency-Key", key)
			if err != nil {
				t.Fatal(err)
			}
			return code, h, b
		}
		count := func(typ string) (c int) {
			for _, e := range r.all() {
				if e.Type == typ {
					c++
				}
			}
			return c
		}
		// the rows the node itself writes; provider events arrive asynchronously and are not a replay's doing
		own := func() (c int) {
			for _, e := range r.all() {
				if !strings.HasPrefix(e.Type, "provider.") {
					c++
				}
			}
			return c
		}

		code, h, b := post("/sessions/s1/prompt", `{"text":"hi"}`, pk)
		if code != 202 || len(b) != 0 || len(h.Values("Idempotency-Replayed")) != 0 {
			t.Fatalf("keyed prompt: %d %q %q, want 202, no body, no Idempotency-Replayed", code, b, h)
		}
		ws.until(typed("node.prompt"))
		head := own()
		code, h, b = post("/sessions/s1/prompt", `{"text":"hi"}`, pk)
		if code != 202 || len(b) != 0 || !slices.Equal(h.Values("Idempotency-Replayed"), []string{"true"}) {
			t.Fatalf("prompt replay: %d %q %q, want 202, no body, Idempotency-Replayed: true", code, b, h)
		}
		if code, h, b = post("/sessions/s1/prompt", `{"text":"bye"}`, pk); code != 422 || len(h.Values("Idempotency-Replayed")) != 0 || strings.Contains(string(b), pk) {
			t.Fatalf("prompt reused with other text: %d %q %s, want 422 without the header or the key", code, h, b)
		}
		if got := own(); got != head || count("node.prompt") != 1 || r.b.Prompts() != 1 {
			t.Fatalf("prompt replay and 422 must write and call nothing: node rows %d -> %d, node.prompt rows %d, provider prompts %d", head, got, count("node.prompt"), r.b.Prompts())
		}

		code, h, b = post("/sessions/s1/abort", `{}`, ak)
		if code != 204 || len(b) != 0 || len(h.Values("Idempotency-Replayed")) != 0 {
			t.Fatalf("keyed abort: %d %q %q, want 204, no body, no Idempotency-Replayed", code, b, h)
		}
		ws.until(typed("node.abort"))
		r.b.Ask("s1", "p2") // a command opened after the abort: a replay must leave it alone
		ws.until(func(f frame) bool { return f.Type == "provider.permission.asked" && f.PermissionID == "p2" })
		head = own()
		code, h, b = post("/sessions/s1/abort", `{}`, ak)
		if code != 204 || len(b) != 0 || !slices.Equal(h.Values("Idempotency-Replayed"), []string{"true"}) {
			t.Fatalf("abort replay: %d %q %q, want 204, no body, Idempotency-Replayed: true", code, b, h)
		}
		if got := own(); got != head || count("node.abort") != 1 {
			t.Fatalf("abort replay must write nothing: node rows %d -> %d, node.abort rows %d", head, got, count("node.abort"))
		}
		if _, apps := n.approvals(t); len(apps) != 1 || apps[0].PermissionID != "p2" { // a re-sent provider abort would have rejected p2
			t.Fatalf("approvals after the abort replay: %+v, want p2 still pending", apps)
		}

		code, b = n.do(t, "GET", "/events", "")
		var page struct{ Events []events.Event }
		if code != 200 {
			t.Fatalf("GET /events: %d %s", code, b)
		}
		decode(t, "EventsResponse", b, &page)
		keys := map[string]string{}
		for _, e := range page.Events {
			if k := keyOf(e.Payload); k != "" {
				keys[e.Type] = k
			}
		}
		if keys["node.prompt"] != pk || keys["node.abort"] != ak || len(keys) != 2 {
			t.Fatalf("keys visible in /events: %v", keys)
		}
		if hs := firstRowsOnly(t, r); len(hs) != 2 {
			t.Fatalf("key holders %+v, want exactly node.prompt and node.abort", hs)
		}
		fb, isFake := r.b.(fakeBackend)
		if !isFake { // only the fake can be scripted to fail a prompt
			return
		}
		// a failed original replays as 502 again, and the header must reach the wire on that path too
		fb.OnPrompt = func(fake.Call) ([]provider.Event, error) { return nil, errors.New("boom-secret") }
		code, h, b = post("/sessions/s1/prompt", `{"text":"x"}`, "e2e-fail-1")
		if code != 502 || len(h.Values("Idempotency-Replayed")) != 0 {
			t.Fatalf("failing keyed prompt: %d %q %s, want 502 without the header", code, h, b)
		}
		code, h, b = post("/sessions/s1/prompt", `{"text":"x"}`, "e2e-fail-1")
		if code != 502 || !slices.Equal(h.Values("Idempotency-Replayed"), []string{"true"}) || strings.Contains(string(b), "boom") || r.b.Prompts() != 2 {
			t.Fatalf("failed prompt replay: %d %q %s prompts %d, want 502, Idempotency-Replayed: true, one more provider call only", code, h, b, r.b.Prompts())
		}
	})
}

// A session the provider lists stamps its rows end to end (provider row, then the node.prompt that
// follows it); a session no row of which has a project stays NULL (absent on the wire).
func TestE2EProjectsOnEvents(t *testing.T) {
	each(t, func(t *testing.T, r *rig) {
		want := "prj_stub"
		if _, ok := r.b.(fakeBackend); ok {
			want = "prj_fake"
		}
		n := serve(t, r, nil)
		ws := n.mustDial(t, 0)
		r.b.Seed("s1")
		r.b.Ask("s1", "p1")
		fs := ws.until(typed("provider.permission.asked"))
		if got := fs[len(fs)-1].ProjectID; got != want {
			t.Fatalf("asked project_id %q, want %q", got, want)
		}
		if err := r.svc.Prompt(ctx, "s9", "hi"); err != nil { // no row of s9 has a project
			t.Fatal(err)
		}
		fs = ws.until(typed("node.prompt"))
		if got := fs[len(fs)-1].ProjectID; got != "" {
			t.Fatalf("first node.prompt of an unknown session project_id %q, want absent", got)
		}
	})
}
