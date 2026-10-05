package api

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

const (
	port = 7878
	tok  = "tok_0123456789abcdefghijklmnopqrstuvwxyzAB" // base64url alphabet, like a generated token
)

var base = fmt.Sprintf("http://127.0.0.1:%d", port)

func cfg() Config {
	return Config{Port: port, Token: tok, ExtraOrigins: []string{"http://app.example:5173"}, Log: slog.New(slog.DiscardHandler)}
}

// testMux stands in for the real handlers, which arrive in a later batch.
func testMux() http.Handler {
	m := newMux()
	route(m, "GET", "/api/v1/ping", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "pong") })
	route(m, "POST", "/api/v1/post", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })
	return m
}

// newReq builds a request from k, v pairs; the "Host" key sets r.Host, every other pair is added as a header.
func newReq(method, target string, kv ...string) *http.Request {
	r := httptest.NewRequest(method, target, nil)
	for i := 0; i < len(kv); i += 2 {
		if kv[i] == "Host" {
			r.Host = kv[i+1]
		} else {
			r.Header.Add(kv[i], kv[i+1])
		}
	}
	return r
}

func do(c Config, r *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	newServer(c, testMux()).ServeHTTP(rec, r)
	return rec
}

// envelope asserts the body is exactly {"error":{"code","message"}} and returns the code.
func envelope(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("%d content-type %q, want application/json", rec.Code, ct)
	}
	var b struct {
		Error struct{ Code, Message string } `json:"error"`
	}
	d := json.NewDecoder(rec.Body)
	d.DisallowUnknownFields()
	if err := d.Decode(&b); err != nil || b.Error.Code == "" || b.Error.Message == "" {
		t.Fatalf("%d body is not the error envelope: %+v, %v", rec.Code, b, err)
	}
	return b.Error.Code
}

func TestHostOriginTokenTable(t *testing.T) {
	auth := "Authorization"
	bearer := "Bearer " + tok
	p := strconv.Itoa(port)
	for _, tc := range []struct {
		name   string
		kv     []string
		status int
		code   string // error code when not 200
	}{
		{"ip host, token", []string{"Host", "127.0.0.1:" + p, auth, bearer}, 200, ""},
		{"localhost host", []string{"Host", "localhost:" + p, auth, bearer}, 200, ""},
		{"ipv6 host", []string{"Host", "[::1]:" + p, auth, bearer}, 200, ""},
		{"rebinding host, valid token", []string{"Host", "evil.com:" + p, auth, bearer}, 403, "host_forbidden"},
		{"rebinding host, evil origin, valid token", []string{"Host", "evil.com:" + p, "Origin", "http://evil.com:" + p, auth, bearer}, 403, "host_forbidden"},
		{"host without port", []string{"Host", "127.0.0.1", auth, bearer}, 403, "host_forbidden"},
		{"tailnet host, unset", []string{"Host", "box.ts.net", auth, bearer}, 403, "host_forbidden"},
		{"tailnet origin, unset", []string{"Origin", "https://box.ts.net", auth, bearer}, 403, "origin_forbidden"},
		{"host with another port", []string{"Host", "127.0.0.1:" + strconv.Itoa(port+1), auth, bearer}, 403, "host_forbidden"},
		{"host subdomain trick", []string{"Host", "localhost.evil.com:" + p, auth, bearer}, 403, "host_forbidden"},
		{"bad host and no token: host wins over token", []string{"Host", "evil.com:" + p}, 403, "host_forbidden"},
		{"bad host and bad origin: host wins over origin", []string{"Host", "evil.com:" + p, "Origin", "http://evil.com"}, 403, "host_forbidden"},
		{"bad origin, valid token", []string{"Origin", "http://evil.com", auth, bearer}, 403, "origin_forbidden"},
		{"bad origin and no token: origin wins over token", []string{"Origin", "http://evil.com"}, 403, "origin_forbidden"},
		{"null origin", []string{"Origin", "null", auth, bearer}, 403, "origin_forbidden"},
		{"empty origin header", []string{"Origin", "", auth, bearer}, 403, "origin_forbidden"},
		{"two origin headers", []string{"Origin", "http://localhost:" + p, "Origin", "http://evil.com", auth, bearer}, 403, "origin_forbidden"},
		{"own origin wrong scheme", []string{"Origin", "https://localhost:" + p, auth, bearer}, 403, "origin_forbidden"},
		{"own origin wrong port", []string{"Origin", "http://localhost:" + strconv.Itoa(port+1), auth, bearer}, 403, "origin_forbidden"},
		{"own origin ip", []string{"Origin", base, auth, bearer}, 200, ""},
		{"own origin localhost", []string{"Origin", "http://localhost:" + p, auth, bearer}, 200, ""},
		{"own origin ipv6", []string{"Origin", "http://[::1]:" + p, auth, bearer}, 200, ""},
		{"allowlisted extra origin", []string{"Origin", "http://app.example:5173", auth, bearer}, 200, ""},
		{"extra origin other port", []string{"Origin", "http://app.example:5174", auth, bearer}, 403, "origin_forbidden"},
		{"no origin, token", []string{auth, bearer}, 200, ""},
		{"no token", nil, 401, "unauthorized"},
		{"wrong token", []string{auth, "Bearer " + tok[:len(tok)-1] + "X"}, 401, "unauthorized"},
		{"token prefix", []string{auth, "Bearer " + tok[:10]}, 401, "unauthorized"},
		{"token plus suffix", []string{auth, bearer + "x"}, 401, "unauthorized"},
		{"empty bearer", []string{auth, "Bearer "}, 401, "unauthorized"},
		{"basic scheme", []string{auth, "Basic " + tok}, 401, "unauthorized"},
		{"lowercase scheme", []string{auth, "bearer " + tok}, 200, ""},
		{"header wins over a right subprotocol", []string{auth, "Bearer wrong", "Sec-WebSocket-Protocol", "tsukuru.v1, bearer." + tok}, 401, "unauthorized"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := do(cfg(), newReq("GET", base+"/api/v1/ping", tc.kv...))
			if rec.Code != tc.status {
				t.Fatalf("status %d, want %d (body %q)", rec.Code, tc.status, rec.Body)
			}
			if tc.status == 200 {
				if rec.Body.String() != "pong" {
					t.Fatalf("body %q, want the mux response", rec.Body)
				}
				return
			}
			if code := envelope(t, rec); code != tc.code {
				t.Fatalf("code %q, want %q", code, tc.code)
			}
			if got := rec.Header().Get("WWW-Authenticate"); (tc.status == 401) != (got == "Bearer") {
				t.Fatalf("status %d but WWW-Authenticate %q (want Bearer on 401 only)", tc.status, got)
			}
			if strings.Contains(rec.Body.String(), "pong") {
				t.Fatal("the mux ran for a rejected request")
			}
		})
	}
}

// TestPublicOriginEdge pins Config.PublicOrigin: exactly one extra Host name (plus :443
// when the URL has no port) and exactly one extra Origin. Forwarded headers decide nothing.
func TestPublicOriginEdge(t *testing.T) {
	bearer := []string{"Authorization", "Bearer " + tok}
	p := strconv.Itoa(port)
	for _, tc := range []struct {
		name, public string
		kv           []string
		status       int
		code         string
	}{
		{"bare host", "https://box.ts.net", []string{"Host", "box.ts.net"}, 200, ""},
		{"host :443", "https://box.ts.net", []string{"Host", "box.ts.net:443"}, 200, ""},
		{"loopback still ok", "https://box.ts.net", []string{"Host", "localhost:" + p}, 200, ""},
		{"host :80", "https://box.ts.net", []string{"Host", "box.ts.net:80"}, 403, "host_forbidden"},
		{"host :8443", "https://box.ts.net", []string{"Host", "box.ts.net:8443"}, 403, "host_forbidden"},
		{"host :P", "https://box.ts.net", []string{"Host", "box.ts.net:" + p}, 403, "host_forbidden"},
		{"other host", "https://box.ts.net", []string{"Host", "other.ts.net"}, 403, "host_forbidden"},
		{"sibling host", "https://box.ts.net", []string{"Host", "evil.box.ts.net"}, 403, "host_forbidden"},
		{"suffix host", "https://box.ts.net", []string{"Host", "box.ts.net.evil.com"}, 403, "host_forbidden"},
		{"uppercase host", "https://box.ts.net", []string{"Host", "BOX.ts.net"}, 403, "host_forbidden"},
		{"empty host", "https://box.ts.net", []string{"Host", ""}, 403, "host_forbidden"},
		{"port variant host", "https://box.ts.net:8443", []string{"Host", "box.ts.net:8443"}, 200, ""},
		{"port variant bare host", "https://box.ts.net:8443", []string{"Host", "box.ts.net"}, 403, "host_forbidden"},
		{"port variant host :443", "https://box.ts.net:8443", []string{"Host", "box.ts.net:443"}, 403, "host_forbidden"},
		{"public origin", "https://box.ts.net", []string{"Origin", "https://box.ts.net"}, 200, ""},
		{"public origin with a public host", "https://box.ts.net", []string{"Host", "box.ts.net", "Origin", "https://box.ts.net"}, 200, ""},
		{"port variant origin", "https://box.ts.net:8443", []string{"Origin", "https://box.ts.net:8443"}, 200, ""},
		{"http origin", "https://box.ts.net", []string{"Origin", "http://box.ts.net"}, 403, "origin_forbidden"},
		{"origin :443", "https://box.ts.net", []string{"Origin", "https://box.ts.net:443"}, 403, "origin_forbidden"},
		{"other origin", "https://box.ts.net", []string{"Origin", "https://other.ts.net"}, 403, "origin_forbidden"},
		{"null origin", "https://box.ts.net", []string{"Origin", "null"}, 403, "origin_forbidden"},
		{"extra origin still ok", "https://box.ts.net", []string{"Origin", "http://app.example:5173"}, 200, ""},
		{"public equals an extra origin", "http://app.example:5173", []string{"Origin", "http://app.example:5173"}, 200, ""},
		{"X-Forwarded-Host is not read", "https://box.ts.net", []string{"Host", "evil.com", "X-Forwarded-Host", "box.ts.net"}, 403, "host_forbidden"},
		{"X-Forwarded-Proto is not read", "https://box.ts.net", []string{"Host", "box.ts.net", "X-Forwarded-Proto", "http"}, 200, ""},
		{"Forwarded is not read", "https://box.ts.net", []string{"Origin", "https://evil.com", "Forwarded", "host=box.ts.net;proto=https"}, 403, "origin_forbidden"},
		{"Tailscale-User-Login is not read", "https://box.ts.net", []string{"Origin", "https://evil.com", "Tailscale-User-Login", "a@b.c"}, 403, "origin_forbidden"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := cfg()
			c.PublicOrigin = tc.public
			rec := do(c, newReq("GET", base+"/api/v1/ping", append(tc.kv, bearer...)...))
			if rec.Code != tc.status {
				t.Fatalf("status %d, want %d (body %q)", rec.Code, tc.status, rec.Body)
			}
			if tc.status != 200 {
				if code := envelope(t, rec); code != tc.code {
					t.Fatalf("code %q, want %q", code, tc.code)
				}
			}
		})
	}
	t.Run("a Tailscale identity header grants no auth", func(t *testing.T) {
		c := cfg()
		c.PublicOrigin = "https://box.ts.net"
		rec := do(c, newReq("GET", base+"/api/v1/ping", "Host", "box.ts.net", "Tailscale-User-Login", "a@b.c"))
		if rec.Code != 401 {
			t.Fatalf("status %d, want 401", rec.Code)
		}
	})
}

func TestEmptyConfiguredTokenRejectsEverything(t *testing.T) {
	c := cfg()
	c.Token = ""
	for _, kv := range [][]string{nil, {"Authorization", "Bearer "}, {"Sec-WebSocket-Protocol", "bearer."}} {
		if rec := do(c, newReq("GET", base+"/api/v1/ping", kv...)); rec.Code != 401 {
			t.Fatalf("headers %q with an empty configured token: status %d, want 401", kv, rec.Code)
		}
	}
}

func TestSubprotocolToken(t *testing.T) {
	for _, tc := range []struct {
		name   string
		kv     []string
		status int
	}{
		{"both entries", []string{"Sec-WebSocket-Protocol", "tsukuru.v1, bearer." + tok}, 200},
		{"bearer entry only", []string{"Sec-WebSocket-Protocol", "bearer." + tok}, 200},
		{"bearer first", []string{"Sec-WebSocket-Protocol", "bearer." + tok + ", tsukuru.v1"}, 200},
		{"entries on two header lines", []string{"Sec-WebSocket-Protocol", "tsukuru.v1", "Sec-WebSocket-Protocol", "bearer." + tok}, 200},
		{"wrong token", []string{"Sec-WebSocket-Protocol", "tsukuru.v1, bearer." + tok[:len(tok)-1] + "X"}, 401},
		{"no bearer entry", []string{"Sec-WebSocket-Protocol", "tsukuru.v1"}, 401},
		{"bare tsukuru.v1 is not a token", []string{"Sec-WebSocket-Protocol", "bearer.tsukuru.v1"}, 401},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if rec := do(cfg(), newReq("GET", base+"/api/v1/ping", tc.kv...)); rec.Code != tc.status {
				t.Fatalf("status %d, want %d", rec.Code, tc.status)
			}
		})
	}
}

// The server echoes tsukuru.v1 and never the bearer entry, whatever the order offered.
func TestSubprotocolEcho(t *testing.T) {
	s := newRig(t).wsServe(nil)
	for _, offer := range [][]string{{"tsukuru.v1", "bearer." + tok}, {"bearer." + tok, "tsukuru.v1"}, {"chat", "bearer." + tok, "tsukuru.v1"}} {
		c, resp, err := s.dial(t, "", func(o *websocket.DialOptions) { o.Subprotocols = offer })
		if err != nil {
			t.Fatalf("offer %v: %v", offer, err)
		}
		if got := resp.Header.Get("Sec-WebSocket-Protocol"); got != "tsukuru.v1" || c.Subprotocol() != "tsukuru.v1" {
			t.Fatalf("offer %v: echoed %q (conn %q), want exactly tsukuru.v1", offer, got, c.Subprotocol())
		}
	}
	// a differently-cased duplicate would make the library echo the wrong spelling: the server refuses to serve it
	c, _, err := s.dial(t, "", func(o *websocket.DialOptions) { o.Subprotocols = []string{"TSUKURU.V1", "tsukuru.v1", "bearer." + tok} })
	if err == nil {
		if got := closeStatus(t, c); got != websocket.StatusProtocolError {
			t.Fatalf("a miscased echo was served: close status %d, want 1002", got)
		}
	}
}

func TestQueryTokenIgnored(t *testing.T) {
	for _, q := range []string{"?token=" + tok, "?access_token=" + tok, "?token=" + tok + "&a=b"} {
		if rec := do(cfg(), newReq("GET", base+"/api/v1/ping"+q)); rec.Code != 401 {
			t.Fatalf("%s: status %d, want 401", q, rec.Code)
		}
	}
	// the same request with the header is fine, so the 401 above is about the query alone
	if rec := do(cfg(), newReq("GET", base+"/api/v1/ping?x=1", "Authorization", "Bearer "+tok)); rec.Code != 200 {
		t.Fatalf("header token: status %d", rec.Code)
	}
}

func TestNoCORSHeaders(t *testing.T) {
	good := []string{"Authorization", "Bearer " + tok, "Origin", "http://app.example:5173"}
	for name, r := range map[string]*http.Request{
		"200":                  newReq("GET", base+"/api/v1/ping", good...),
		"401":                  newReq("GET", base+"/api/v1/ping", "Origin", "http://app.example:5173"),
		"403 host":             newReq("GET", base+"/api/v1/ping", append([]string{"Host", "evil.com:7878"}, good...)...),
		"403 origin":           newReq("GET", base+"/api/v1/ping", "Origin", "http://evil.com", "Authorization", "Bearer "+tok),
		"404":                  newReq("GET", base+"/api/v1/nope", good...),
		"405":                  newReq("PUT", base+"/api/v1/ping", good...),
		"preflight":            newReq("OPTIONS", base+"/api/v1/ping", "Origin", "http://app.example:5173", "Access-Control-Request-Method", "GET"),
		"preflight with token": newReq("OPTIONS", base+"/api/v1/ping", append([]string{"Access-Control-Request-Method", "GET"}, good...)...),
	} {
		rec := do(cfg(), r)
		for k := range rec.Header() {
			if strings.HasPrefix(strings.ToLower(k), "access-control-") {
				t.Errorf("%s (%d): CORS header %s", name, rec.Code, k)
			}
		}
		if rec.Header().Get("Set-Cookie") != "" {
			t.Errorf("%s: cookie set", name)
		}
	}
}

func TestNotFoundAndMethodEnvelope(t *testing.T) {
	good := []string{"Authorization", "Bearer " + tok}
	for _, tc := range []struct {
		name, method, path string
		status             int
		code, allow        string
	}{
		{"method route wins over the method-less 405", "GET", "/api/v1/ping", 200, "", ""},
		{"HEAD rides the GET route", "HEAD", "/api/v1/ping", 200, "", ""},
		{"wrong method", "POST", "/api/v1/ping", 405, "method_not_allowed", "GET"},
		{"wrong method other route", "GET", "/api/v1/post", 405, "method_not_allowed", "POST"},
		{"its own method", "POST", "/api/v1/post", 204, "", ""},
		{"unknown path", "GET", "/api/v1/nope", 404, "not_found", ""},
		{"unknown nested path", "POST", "/api/v1/ping/x", 404, "not_found", ""},
		{"root", "GET", "/", 404, "not_found", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := do(cfg(), newReq(tc.method, base+tc.path, good...))
			if rec.Code != tc.status {
				t.Fatalf("status %d, want %d", rec.Code, tc.status)
			}
			if got := rec.Header().Get("Allow"); got != tc.allow {
				t.Fatalf("Allow %q, want %q", got, tc.allow)
			}
			if tc.code == "" {
				return
			}
			if code := envelope(t, rec); code != tc.code {
				t.Fatalf("code %q, want %q", code, tc.code)
			}
		})
	}
	t.Run("unauthenticated 404 is still 401", func(t *testing.T) {
		if rec := do(cfg(), newReq("GET", base+"/api/v1/nope")); rec.Code != 401 {
			t.Fatalf("status %d: an unknown route must not reveal itself without a token", rec.Code)
		}
	})
}

func TestLogNeverHasToken(t *testing.T) {
	var buf bytes.Buffer
	c := cfg()
	c.Log = slog.New(slog.NewTextHandler(&buf, nil))
	secretQ := "qsecret123"
	for _, r := range []*http.Request{
		newReq("GET", base+"/api/v1/ping?token="+tok+"&x="+secretQ, "Authorization", "Bearer "+tok, "Cookie", "sid=cookiesecret"),
		newReq("GET", base+"/api/v1/ping", "Sec-WebSocket-Protocol", "tsukuru.v1, bearer."+tok),
		newReq("GET", base+"/api/v1/ping", "Authorization", "Bearer wrongtokenvalue"),
		newReq("GET", base+"/api/v1/ping?"+secretQ, "Host", "evil.com:7878", "Authorization", "Bearer "+tok),
		newReq("POST", base+"/api/v1/nope", "Authorization", "Bearer "+tok),
	} {
		do(c, r)
	}
	// the command route: the real handlers over a store holding one command, logging to the same buffer
	g := newRig(t)
	g.ingest(asked("per_1", "s1"))
	cmd := "/api/v1/commands/" + g.reply("per_1", "once").CommandID
	srv := New(c, g.svc, g.st, g.p)
	for _, tc := range []struct {
		path   string
		status int
	}{{cmd, 200}, {"/api/v1/commands/cmd-0000000000000000", 404}} {
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, newReq("GET", base+tc.path, "Authorization", "Bearer "+tok))
		if rec.Code != tc.status || strings.Contains(rec.Body.String(), tok) {
			t.Fatalf("GET %s: %d %q, want %d and no token in the body", tc.path, rec.Code, rec.Body, tc.status)
		}
	}
	out := buf.String()
	for _, secret := range []string{tok, "bearer.", "wrongtokenvalue", secretQ, "cookiesecret", "Authorization", "Sec-WebSocket-Protocol", "evil.com", "?"} {
		if strings.Contains(out, secret) {
			t.Fatalf("log leaks %q:\n%s", secret, out)
		}
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 7 {
		t.Fatalf("%d log lines for 7 requests:\n%s", len(lines), out)
	}
	for i, want := range []string{"method=GET path=/api/v1/ping status=200", "method=GET path=/api/v1/ping status=200", "method=GET path=/api/v1/ping status=401", "method=GET path=/api/v1/ping status=403", "method=POST path=/api/v1/nope status=404",
		"method=GET path=" + cmd + " status=200", "method=GET path=/api/v1/commands/cmd-0000000000000000 status=404"} {
		if !strings.Contains(lines[i], want) || !strings.Contains(lines[i], "dur=") {
			t.Fatalf("line %d %q lacks %q and dur=", i, lines[i], want)
		}
	}
}

func TestConfigRedactsToken(t *testing.T) {
	c := cfg()
	var buf bytes.Buffer
	slog.New(slog.NewJSONHandler(&buf, nil)).Info("cfg", "config", c)
	slog.New(slog.NewTextHandler(&buf, nil)).Info("cfg", "config", c)
	out := buf.String()
	for _, f := range []string{"%v", "%+v", "%#v", "%s"} {
		out += fmt.Sprintf(f, c) + fmt.Sprintf(f, &c)
	}
	if strings.Contains(out, tok) {
		t.Fatalf("config rendering leaks the token:\n%s", out)
	}
	if !strings.Contains(out, "***") || !strings.Contains(out, "7878") {
		t.Fatalf("rendering should show the port and a masked token:\n%s", out)
	}
}

// liveServer runs the chain behind a real listener on an ephemeral port.
func liveServer(t *testing.T, mux http.Handler, log *slog.Logger) (addr string, p int) {
	t.Helper()
	srv := httptest.NewUnstartedServer(nil)
	p = srv.Listener.Addr().(*net.TCPAddr).Port
	c := cfg()
	c.Port, c.Log = p, log
	srv.Config.Handler = newServer(c, mux)
	srv.Start()
	t.Cleanup(srv.Close)
	return srv.Listener.Addr().String(), p
}

func TestLiveHostAndHijack(t *testing.T) {
	var buf syncBuf
	mux := newMux()
	route(mux, "GET", "/api/v1/hijack", func(w http.ResponseWriter, r *http.Request) {
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Errorf("hijack through the chain: %v", err)
			return
		}
		defer conn.Close()
		fmt.Fprint(conn, "HTTP/1.1 101 Switching Protocols\r\n\r\n")
	})
	addr, p := liveServer(t, mux, slog.New(slog.NewTextHandler(&buf, nil)))
	get := func(host, path string) int {
		conn, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		fmt.Fprintf(conn, "GET %s HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer %s\r\nConnection: close\r\n\r\n", path, host, tok)
		line, _ := bufio.NewReader(conn).ReadString('\n')
		f := strings.Fields(line)
		if len(f) < 2 {
			t.Fatalf("status line %q", line)
		}
		n, _ := strconv.Atoi(f[1])
		return n
	}
	if got := get("evil.com:"+strconv.Itoa(p), "/api/v1/hijack"); got != 403 {
		t.Fatalf("rebinding over the wire: %d, want 403", got)
	}
	if got := get("127.0.0.1:"+strconv.Itoa(p), "/api/v1/hijack"); got != 101 {
		t.Fatalf("hijack over the wire: %d, want 101", got)
	}
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(buf.String(), "status=101") && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if out := buf.String(); !strings.Contains(out, "status=101") || !strings.Contains(out, "status=403") {
		t.Fatalf("log should record 403 and the hijack as 101:\n%s", out)
	}
}

// syncBuf is a log sink safe to read while the server goroutine writes.
type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *syncBuf) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

func TestServerWait(t *testing.T) {
	s := newServer(cfg(), testMux())
	s.wg.Add(1)
	done := make(chan struct{})
	go func() { s.Wait(); close(done) }()
	select {
	case <-done:
		t.Fatal("Wait returned with a handler still registered")
	case <-time.After(50 * time.Millisecond):
	}
	s.wg.Done()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Wait did not return after the handler finished")
	}
}
