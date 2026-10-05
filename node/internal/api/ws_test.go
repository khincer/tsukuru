package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"tsukuru/node/internal/events"
	"tsukuru/node/internal/schematest"
)

var errEnough = errors.New("enough")

// appendN autocommits n schema-valid events; it is safe to call off the test goroutine.
func appendN(st *events.Store, n int) error {
	for i := 0; i < n; i++ {
		if _, err := st.Append(ctx, nil, events.Event{TS: "t", Type: "node.abort", SessionID: "s1", Payload: []byte(`{"session_id":"s1"}`)}); err != nil {
			return err
		}
	}
	return nil
}

// runTail runs tail until n events were sent and returns their seqs; a tail that is
// stuck (a lost wake-up) fails after 10s with what it had delivered.
func runTail(t *testing.T, src source, from int64, n int, onSend func(events.Event)) []int64 {
	t.Helper()
	c, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var got []int64
	err := tail(c, src, from, func(_ context.Context, e events.Event) error {
		got = append(got, e.Seq)
		if onSend != nil {
			onSend(e)
		}
		if len(got) == n {
			return errEnough
		}
		return nil
	})
	if !errors.Is(err, errEnough) {
		t.Fatalf("tail ended with %v after %d of %d events: %v", err, len(got), n, got)
	}
	return got
}

// afterRead appends to the log right after the first ReadN returned: a commit in the
// window between the read and the wait.
type afterRead struct {
	source
	once sync.Once
	do   func()
}

func (a *afterRead) ReadN(c context.Context, from int64, limit int) ([]events.Event, error) {
	evs, err := a.source.ReadN(c, from, limit)
	a.once.Do(a.do)
	return evs, err
}

func TestTailNoGapNoDup(t *testing.T) {
	t.Run("appends racing the catch-up", func(t *testing.T) {
		g := newRig(t)
		go func() {
			if err := appendN(g.st, 300); err != nil {
				t.Error(err)
			}
		}()
		if got := runTail(t, g.st, 0, 300, nil); !slices.Equal(got, rng(1, 300)) {
			t.Fatalf("seqs %v", got)
		}
	})
	t.Run("resumes after from", func(t *testing.T) {
		g := newRig(t)
		g.seed(10)
		go func() {
			if err := appendN(g.st, 100); err != nil {
				t.Error(err)
			}
		}()
		if got := runTail(t, g.st, 4, 106, nil); !slices.Equal(got, rng(5, 110)) {
			t.Fatalf("seqs %v", got)
		}
	})
	t.Run("a commit between the read and the wait is not lost", func(t *testing.T) {
		g := newRig(t)
		g.seed(1)
		src := &afterRead{source: g.st, do: func() { g.seed(1) }}
		if got := runTail(t, src, 0, 2, nil); !slices.Equal(got, []int64{1, 2}) {
			t.Fatalf("seqs %v", got)
		}
	})
}

func TestTailCoalescedWakes(t *testing.T) {
	t.Run("ten commits while send is blocked", func(t *testing.T) {
		g := newRig(t)
		g.seed(1)
		started, release := make(chan struct{}), make(chan struct{})
		go func() {
			<-started
			if err := appendN(g.st, 10); err != nil {
				t.Error(err)
			}
			close(release)
		}()
		got := runTail(t, g.st, 0, 11, func(e events.Event) {
			if e.Seq == 1 {
				close(started)
				<-release
			}
		})
		if !slices.Equal(got, rng(1, 11)) {
			t.Fatalf("seqs %v", got)
		}
	})
	t.Run("a backlog over one page needs no wake-up", func(t *testing.T) {
		g := newRig(t)
		g.seed(1200)
		if got := runTail(t, g.st, 0, 1200, nil); !slices.Equal(got, rng(1, 1200)) {
			t.Fatalf("%d seqs, first %v", len(got), got[:3])
		}
	})
}

// wsSrv serves the rig through the real chain on a real listener.
type wsSrv struct {
	*Server
	addr string
	stop context.CancelFunc // cancels the server's base context, which is what shutdown does
}

func (g *rig) wsServe(tune func(*Config)) *wsSrv {
	g.t.Helper()
	ts := httptest.NewUnstartedServer(nil)
	root, stop := context.WithCancel(ctx)
	ts.Config.BaseContext = func(net.Listener) context.Context { return root }
	c := cfg()
	c.Port = ts.Listener.Addr().(*net.TCPAddr).Port
	if tune != nil {
		tune(&c)
	}
	s := New(c, g.svc, g.st, g.p)
	ts.Config.Handler = s
	ts.Start()
	g.t.Cleanup(func() { stop(); ts.Close() })
	return &wsSrv{s, ts.Listener.Addr().String(), stop}
}

// dial offers tsukuru.v1 and the bearer entry unless mod says otherwise.
func (s *wsSrv) dial(t *testing.T, query string, mod ...func(*websocket.DialOptions)) (*websocket.Conn, *http.Response, error) {
	t.Helper()
	o := &websocket.DialOptions{Subprotocols: []string{"tsukuru.v1", "bearer." + tok}}
	for _, m := range mod {
		m(o)
	}
	c, resp, err := websocket.Dial(ctx, "ws://"+s.addr+"/api/v1/ws"+query, o)
	if c != nil {
		t.Cleanup(func() { c.CloseNow() })
	}
	return c, resp, err
}

func (s *wsSrv) mustDial(t *testing.T, query string, mod ...func(*websocket.DialOptions)) *websocket.Conn {
	t.Helper()
	c, _, err := s.dial(t, query, mod...)
	if err != nil {
		t.Fatalf("dial %q: %v", query, err)
	}
	return c
}

// readSeqs reads n text frames, each of which must be a schema-valid Event.
func readSeqs(t *testing.T, c *websocket.Conn, n int) []int64 {
	t.Helper()
	var out []int64
	for len(out) < n {
		rc, cancel := context.WithTimeout(ctx, 5*time.Second)
		typ, b, err := c.Read(rc)
		cancel()
		if err != nil {
			t.Fatalf("after %d of %d frames: %v", len(out), n, err)
		}
		if typ != websocket.MessageText {
			t.Fatalf("frame type %v, want text", typ)
		}
		if err := schematest.Valid(t, "Event", b); err != nil {
			t.Fatalf("frame is not an Event: %v\n%s", err, b)
		}
		var e events.Event
		if err := json.Unmarshal(b, &e); err != nil {
			t.Fatal(err)
		}
		out = append(out, e.Seq)
	}
	return out
}

// closeStatus reads until the connection ends and returns the close code the server sent.
func closeStatus(t *testing.T, c *websocket.Conn) websocket.StatusCode {
	t.Helper()
	rc, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_, b, err := c.Read(rc)
	if err == nil {
		t.Fatalf("got a frame %q, want the connection to close", b)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the connection stayed open: %v", err)
	}
	return websocket.CloseStatus(err)
}

// drained reports whether every WS handler returned within d.
func drained(s *Server, d time.Duration) bool {
	done := make(chan struct{})
	go func() { s.Wait(); close(done) }()
	select {
	case <-done:
		return true
	case <-time.After(d):
		return false
	}
}

func TestWSStream(t *testing.T) {
	g := newRig(t)
	g.seed(5)
	s := g.wsServe(nil)
	c, resp, err := s.dial(t, "?from_seq=0")
	if err != nil || resp.StatusCode != 101 {
		t.Fatalf("dial: %v %v", resp, err)
	}
	if got := readSeqs(t, c, 5); !slices.Equal(got, rng(1, 5)) {
		t.Fatalf("backlog %v", got)
	}
	g.seed(2) // live events follow the backlog
	if got := readSeqs(t, c, 2); !slices.Equal(got, []int64{6, 7}) {
		t.Fatalf("live %v", got)
	}
	if got := readSeqs(t, s.mustDial(t, "?from_seq=3"), 4); !slices.Equal(got, rng(4, 7)) { // resume
		t.Fatalf("resume from 3: %v", got)
	}
	if got := readSeqs(t, s.mustDial(t, ""), 7); !slices.Equal(got, rng(1, 7)) { // from_seq defaults to 0
		t.Fatalf("default from_seq: %v", got)
	}
	head := s.mustDial(t, "?from_seq=7") // exactly at the head: nothing to replay
	g.seed(1)
	if got := readSeqs(t, head, 1); !slices.Equal(got, []int64{8}) {
		t.Fatalf("from the head: %v", got)
	}
}

// Shutdown waits for hijacked handlers, which http.Server.Shutdown does not track, through Server.Wait.
func TestWSWaitTracksHandlers(t *testing.T) {
	g := newRig(t)
	s := g.wsServe(nil)
	c := s.mustDial(t, "")
	if drained(s.Server, 100*time.Millisecond) {
		t.Fatal("Wait returned while a WS handler was running")
	}
	c.Close(websocket.StatusNormalClosure, "")
	if !drained(s.Server, 5*time.Second) {
		t.Fatal("Wait did not return after the client left")
	}
}

func TestWSMissingSubprotocol400(t *testing.T) {
	g := newRig(t)
	g.seed(5)
	s := g.wsServe(nil)
	only := func(sp ...string) func(*websocket.DialOptions) {
		return func(o *websocket.DialOptions) {
			o.Subprotocols = sp
			o.HTTPHeader = http.Header{"Authorization": {"Bearer " + tok}}
		}
	}
	for _, tc := range []struct {
		name, query string
		mod         func(*websocket.DialOptions)
		status      int
	}{
		{"no subprotocol", "", only(), 400},
		{"only a bearer entry", "", only("bearer." + tok), 400},
		{"another subprotocol", "", only("chat"), 400},
		{"wrong case", "", only("TSUKURU.V1"), 400},
		{"bad from_seq", "?from_seq=abc", nil, 400},
		{"negative from_seq", "?from_seq=-1", nil, 400},
		{"overflowing from_seq", "?from_seq=99999999999999999999", nil, 400},
		{"empty from_seq", "?from_seq=", nil, 400},
		{"ahead of the head", "?from_seq=6", nil, 400},
		{"at the head", "?from_seq=5", nil, 101},
		{"ok", "", nil, 101},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mod []func(*websocket.DialOptions)
			if tc.mod != nil {
				mod = append(mod, tc.mod)
			}
			_, resp, err := s.dial(t, tc.query, mod...)
			if resp == nil || resp.StatusCode != tc.status || (err == nil) != (tc.status == 101) {
				t.Fatalf("resp %v err %v, want %d", resp, err, tc.status)
			}
			if tc.status == 101 {
				return
			}
			body, _ := io.ReadAll(resp.Body)
			var e struct{ Error struct{ Code string } }
			if schematest.Valid(t, "Error", body) != nil || json.Unmarshal(body, &e) != nil || e.Error.Code != "bad_request" {
				t.Fatalf("body %q is not the bad_request envelope", body)
			}
		})
	}
}

func TestWSSecurity(t *testing.T) {
	g := newRig(t)
	g.seed(1)
	s := g.wsServe(nil)
	p := s.addr[strings.LastIndex(s.addr, ":")+1:]
	host := func(h string) func(*websocket.DialOptions) { return func(o *websocket.DialOptions) { o.Host = h } }
	origin := func(v string) func(*websocket.DialOptions) {
		return func(o *websocket.DialOptions) { o.HTTPHeader = http.Header{"Origin": {v}} }
	}
	for _, tc := range []struct {
		name, query string
		mods        []func(*websocket.DialOptions)
		status      int
	}{
		{"no origin", "", nil, 101},
		{"own origin", "", []func(*websocket.DialOptions){origin("http://127.0.0.1:" + p)}, 101},
		{"own origin by name", "", []func(*websocket.DialOptions){origin("http://localhost:" + p)}, 101},
		{"own origin ipv6", "", []func(*websocket.DialOptions){origin("http://[::1]:" + p)}, 101},
		{"allowlisted origin", "", []func(*websocket.DialOptions){origin("http://app.example:5173")}, 101},
		{"bad origin", "", []func(*websocket.DialOptions){origin("http://evil.com")}, 403},
		{"own origin wrong scheme", "", []func(*websocket.DialOptions){origin("https://localhost:" + p)}, 403},
		{"rebinding host", "", []func(*websocket.DialOptions){host("evil.com:" + p)}, 403},
		{"rebinding host and origin", "", []func(*websocket.DialOptions){host("evil.com:" + p), origin("http://evil.com:" + p)}, 403},
		{"no token", "", []func(*websocket.DialOptions){func(o *websocket.DialOptions) { o.Subprotocols = []string{"tsukuru.v1"} }}, 401},
		{"token only in the query", "?token=" + tok, []func(*websocket.DialOptions){func(o *websocket.DialOptions) { o.Subprotocols = []string{"tsukuru.v1"} }}, 401},
		{"wrong token", "", []func(*websocket.DialOptions){func(o *websocket.DialOptions) { o.Subprotocols = []string{"tsukuru.v1", "bearer.x"} }}, 401},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, resp, err := s.dial(t, tc.query, tc.mods...)
			if resp == nil || resp.StatusCode != tc.status || (err == nil) != (tc.status == 101) {
				t.Fatalf("resp %v err %v, want %d", resp, err, tc.status)
			}
		})
	}
}

// TestWSPublicOrigin: behind a proxy that rewrites Host to loopback, the browser still
// sends the public Origin, and only the exact https one upgrades.
func TestWSPublicOrigin(t *testing.T) {
	g := newRig(t)
	g.seed(1)
	s := g.wsServe(func(c *Config) { c.PublicOrigin = "https://box.ts.net" })
	origin := func(v string) func(*websocket.DialOptions) {
		return func(o *websocket.DialOptions) { o.HTTPHeader = http.Header{"Origin": {v}} }
	}
	for _, tc := range []struct {
		origin string
		status int
	}{
		{"https://box.ts.net", 101},
		{"http://box.ts.net", 403},
		{"https://box.ts.net:443", 403},
		{"https://other.ts.net", 403},
	} {
		_, resp, err := s.dial(t, "", origin(tc.origin))
		if resp == nil || resp.StatusCode != tc.status || (err == nil) != (tc.status == 101) {
			t.Errorf("origin %q: resp %v err %v, want %d", tc.origin, resp, err, tc.status)
		}
	}
}

func TestWSCap503(t *testing.T) {
	t.Run("excess is refused, the rest continue, a freed slot is reusable", func(t *testing.T) {
		g := newRig(t)
		g.seed(1)
		s := g.wsServe(func(c *Config) { c.MaxConns = 2 })
		a, b := s.mustDial(t, ""), s.mustDial(t, "")
		_, resp, err := s.dial(t, "")
		if err == nil || resp == nil || resp.StatusCode != 503 {
			t.Fatalf("third client: %v %v, want 503", resp, err)
		}
		body, _ := io.ReadAll(resp.Body)
		var e struct{ Error struct{ Code string } }
		if schematest.Valid(t, "Error", body) != nil || json.Unmarshal(body, &e) != nil || e.Error.Code != "too_many_connections" {
			t.Fatalf("503 body %q", body)
		}
		g.seed(1)
		if got := readSeqs(t, a, 2); !slices.Equal(got, []int64{1, 2}) {
			t.Fatalf("existing client a: %v", got)
		}
		if got := readSeqs(t, b, 2); !slices.Equal(got, []int64{1, 2}) {
			t.Fatalf("existing client b: %v", got)
		}
		if err := b.Close(websocket.StatusNormalClosure, ""); err != nil {
			t.Fatal(err)
		}
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
			_, resp, err := s.dial(t, "")
			if err == nil {
				break
			}
			if resp == nil || resp.StatusCode != 503 || time.Now().After(deadline) {
				t.Fatalf("after a client left: %v %v", resp, err)
			}
		}
	})
	t.Run("a refused handshake frees its slot", func(t *testing.T) {
		g := newRig(t)
		s := g.wsServe(func(c *Config) { c.MaxConns = 1 })
		for i := 0; i < 3; i++ {
			if _, resp, _ := s.dial(t, "?from_seq=abc"); resp == nil || resp.StatusCode != 400 {
				t.Fatalf("bad from_seq: %v", resp)
			}
		}
		s.mustDial(t, "") // would be a 503 if a 400 kept its slot
	})
	t.Run("the default cap is 16", func(t *testing.T) {
		g := newRig(t)
		s := g.wsServe(nil)
		for i := 0; i < 16; i++ {
			s.mustDial(t, "")
		}
		if _, resp, err := s.dial(t, ""); err == nil || resp == nil || resp.StatusCode != 503 {
			t.Fatalf("17th client: %v %v, want 503", resp, err)
		}
	})
}

func TestWSKeepalive(t *testing.T) {
	const ping = 100 * time.Millisecond
	tune := func(c *Config) { c.PingInterval = ping }
	t.Run("a client that never reads is closed", func(t *testing.T) {
		g := newRig(t)
		s := g.wsServe(tune)
		s.mustDial(t, "") // never calls Read, so it never answers a ping
		if !drained(s.Server, 5*time.Second) {
			t.Fatal("the handler of a silent client is still running")
		}
	})
	t.Run("a reading client stays open", func(t *testing.T) {
		g := newRig(t)
		s := g.wsServe(tune)
		c := s.mustDial(t, "")
		frames := make(chan int64, 4)
		go func() {
			for {
				_, b, err := c.Read(ctx)
				if err != nil {
					return
				}
				var e events.Event
				json.Unmarshal(b, &e)
				frames <- e.Seq
			}
		}()
		time.Sleep(12 * ping)
		g.seed(1)
		select {
		case seq := <-frames:
			if seq != 1 {
				t.Fatalf("seq %d", seq)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("no frame after 12 ping intervals: the connection was closed")
		}
	})
}

func TestWSClientDataCloses(t *testing.T) {
	for _, tc := range []struct {
		name string
		n    int
		want websocket.StatusCode
	}{
		{"a small frame is a policy violation", 10, websocket.StatusPolicyViolation},
		{"exactly the read limit is still a data frame", 1024, websocket.StatusPolicyViolation},
		{"one byte over the read limit", 1025, websocket.StatusMessageTooBig},
		{"2 KiB is over the read limit", 2048, websocket.StatusMessageTooBig},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newRig(t)
			s := g.wsServe(nil)
			c := s.mustDial(t, "")
			if err := c.Write(ctx, websocket.MessageText, []byte(strings.Repeat("x", tc.n))); err != nil {
				t.Fatal(err)
			}
			if got := closeStatus(t, c); got != tc.want {
				t.Fatalf("close status %d, want %d", got, tc.want)
			}
			if !drained(s.Server, 5*time.Second) {
				t.Fatal("the handler did not end")
			}
		})
	}
}

func TestWSSlowConsumer(t *testing.T) {
	g := newRig(t)
	var logs syncBuf
	s := g.wsServe(func(c *Config) {
		c.WriteTimeout = 200 * time.Millisecond
		c.Log = slog.New(slog.NewTextHandler(&logs, nil))
	})
	slow := s.mustDial(t, "") // never reads
	fast := s.mustDial(t, "")
	const n = 1000
	payload, _ := json.Marshal(map[string]string{"session_id": "s1", "text": strings.Repeat("x", 16<<10)})
	got := make(chan []int64, 1)
	go func() {
		var seqs []int64
		for len(seqs) < n {
			rc, cancel := context.WithTimeout(ctx, 20*time.Second)
			_, b, err := fast.Read(rc)
			cancel()
			if err != nil {
				break
			}
			var e events.Event
			json.Unmarshal(b, &e)
			seqs = append(seqs, e.Seq)
		}
		got <- seqs
	}()
	for i := 0; i < n; i++ {
		if _, err := g.st.Append(ctx, nil, events.Event{TS: "t", Type: "node.prompt", SessionID: "s1", Payload: payload}); err != nil {
			t.Fatal(err)
		}
	}
	if seqs := <-got; !slices.Equal(seqs, rng(1, n)) {
		t.Fatalf("the healthy client got %d events, first %v: want all %d in order", len(seqs), seqs[:min(3, len(seqs))], n)
	}
	fast.Close(websocket.StatusNormalClosure, "")
	if !drained(s.Server, 5*time.Second) { // the 200ms write timeout ended it long ago; the 10s default would not have
		t.Fatal("the slow client's handler is still running")
	}
	if !strings.Contains(logs.String(), "slow consumer") {
		t.Fatalf("log lacks \"slow consumer\":\n%s", logs.String())
	}
	read := 0 // what the kernel buffers held, then the connection is dead
	for {
		rc, cancel := context.WithTimeout(ctx, 5*time.Second)
		_, _, err := slow.Read(rc)
		cancel()
		if err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				t.Fatal("the slow client's connection is still open")
			}
			break
		}
		read++
	}
	if read >= n {
		t.Fatalf("the slow client received all %d events", read)
	}
}

func TestWSCloseCodes(t *testing.T) {
	t.Run("shutdown closes with 1001", func(t *testing.T) {
		g := newRig(t)
		s := g.wsServe(nil)
		c := s.mustDial(t, "")
		s.stop()
		if got := closeStatus(t, c); got != websocket.StatusGoingAway {
			t.Fatalf("close status %d, want 1001", got)
		}
		if !drained(s.Server, 5*time.Second) {
			t.Fatal("Wait did not drain")
		}
	})
	t.Run("shutdown during an unanswered ping still closes with 1001", func(t *testing.T) {
		g := newRig(t)
		s := g.wsServe(func(c *Config) { c.PingInterval = 300 * time.Millisecond })
		c := s.mustDial(t, "") // never reads, so the first ping (at 300ms) stays unanswered until 600ms
		time.Sleep(450 * time.Millisecond)
		s.stop()
		if got := closeStatus(t, c); got != websocket.StatusGoingAway {
			t.Fatalf("close status %d, want 1001", got)
		}
	})
	t.Run("a store error closes with 1011", func(t *testing.T) {
		g := newRig(t)
		s := g.wsServe(nil)
		c := s.mustDial(t, "")
		tx, err := g.st.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := g.st.Append(ctx, tx, events.Event{TS: "t", Type: "node.abort", SessionID: "s1", Payload: []byte(`{"session_id":"s1"}`)}); err != nil {
			t.Fatal(err)
		}
		g.st.Close()                            // the next read fails ...
		if err := g.st.Commit(tx); err != nil { // ... and this commit wakes the tail to hit it
			t.Fatalf("commit: %v", err)
		}
		if got := closeStatus(t, c); got != websocket.StatusInternalError {
			t.Fatalf("close status %d, want 1011", got)
		}
	})
}

// plant writes one non-test Go file per name under a fresh root and returns the root.
func plant(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, src := range files {
		if err := os.WriteFile(filepath.Join(root, name), []byte("package p\n"+src+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestScanSourcePlantedViolation(t *testing.T) {
	for _, tc := range []struct {
		name  string
		files map[string]string
		bad   []string // files that must be reported, nothing else
		sites int
	}{
		{"tls skip", map[string]string{"a.go": "var c = tls.Config{InsecureSkipVerify: true}"}, []string{"a.go"}, 0},
		{"wildcard", map[string]string{"a.go": `var o = websocket.AcceptOptions{OriginPatterns: []string{"*"}}`}, []string{"a.go"}, 1},
		{"subdomain wildcard", map[string]string{"a.go": `var o = websocket.AcceptOptions{OriginPatterns: []string{"ok.test", "*.evil.test"}}`}, []string{"a.go"}, 1},
		{"raw string wildcard", map[string]string{"a.go": "var o = websocket.AcceptOptions{OriginPatterns: []string{`*`}}"}, []string{"a.go"}, 1},
		{"derived patterns", map[string]string{"a.go": "var o = websocket.AcceptOptions{OriginPatterns: originPatterns(c)}"}, nil, 1},
		{"fixed non-wildcard", map[string]string{"a.go": `var o = websocket.AcceptOptions{OriginPatterns: []string{"localhost:5173"}}`}, nil, 1},
		{"comment only", map[string]string{"a.go": "// InsecureSkipVerify and OriginPatterns: []string{\"*\"} are forbidden\n\t// so is InsecureSkipVerify"}, nil, 0},
		{"test files ignored", map[string]string{"a_test.go": "var c = tls.Config{InsecureSkipVerify: true}\nvar o = websocket.AcceptOptions{OriginPatterns: []string{\"*\"}}"}, nil, 0},
		{"only the bad file", map[string]string{"ok.go": "var o = websocket.AcceptOptions{OriginPatterns: originPatterns(c)}", "bad.go": "var c = tls.Config{InsecureSkipVerify: true}"}, []string{"bad.go"}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, sites := scanSource(plant(t, tc.files))
			if len(got) != len(tc.bad) || sites != tc.sites {
				t.Fatalf("violations %q (want %d), sites %d (want %d)", got, len(tc.bad), sites, tc.sites)
			}
			for i, f := range tc.bad {
				if !strings.HasPrefix(got[i], f+":") {
					t.Fatalf("violation %q does not name %s", got[i], f)
				}
			}
		})
	}
}

// Regression guard, not a proof: only the line holding OriginPatterns is inspected, so a
// pattern literal split over several lines slips past. A false positive is fixed by
// rewording the source, never by an allowlist here.
func TestNoInsecureSkipVerifyOrWildcardOrigin(t *testing.T) {
	bad, sites := scanSource(filepath.Join("..", ".."))
	if sites == 0 {
		t.Fatal("no OriginPatterns site found: the scan root is wrong, so this proves nothing")
	}
	if len(bad) != 0 {
		t.Fatalf("TLS verification skipped or wildcard WebSocket origin:\n  %s", strings.Join(bad, "\n  "))
	}
}

// wildcardLit matches a string literal (interpreted or raw) that holds a "*".
var wildcardLit = regexp.MustCompile("\"[^\"]*[*][^\"]*\"|`[^`]*[*][^`]*`")

// scanSource reports every non-test Go file under root that names the TLS-skip flag (in
// coder/websocket's AcceptOptions the same name also disables the origin check) or puts a
// wildcard string literal on an OriginPatterns line, plus how many OriginPatterns sites it
// saw (a scan that saw none proves nothing). Full-line // comments are ignored.
func scanSource(root string) (violations []string, sites int) {
	needle := "Insecure" + "SkipVerify" // concatenated so no source file matches itself
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(d.Name(), ".go") || strings.HasSuffix(d.Name(), "_test.go") {
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		for i, line := range strings.Split(string(b), "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "//") {
				continue
			}
			at := fmt.Sprintf("%s:%d", filepath.ToSlash(rel), i+1)
			if strings.Contains(line, needle) {
				violations = append(violations, at+": "+needle)
			}
			if _, after, ok := strings.Cut(line, "OriginPatterns"); ok {
				sites++
				if wildcardLit.MatchString(after) {
					violations = append(violations, at+": wildcard OriginPatterns literal")
				}
			}
		}
		return nil
	})
	if err != nil {
		violations = append(violations, "scan failed: "+err.Error())
	}
	return violations, sites
}
