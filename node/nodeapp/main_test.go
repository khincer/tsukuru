package nodeapp

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	_ "unsafe" // for go:linkname

	"github.com/coder/websocket"
	"go.yaml.in/yaml/v3"

	"tsukuru/node/internal/api"
	"tsukuru/node/internal/commands"
	"tsukuru/node/internal/events"
	"tsukuru/node/internal/provider"
	"tsukuru/node/internal/provider/fake"
	"tsukuru/node/internal/provider/opencode"
	"tsukuru/node/internal/provider/opencode/ocstub"
)

var urlRe = regexp.MustCompile(`tsukuru: open (\S+)`)

// webServingRe picks the absolute path out of the "web: serving" line run prints
// once TSUKURU_WEB_DIR is validated.
var webServingRe = regexp.MustCompile(`(?m)^tsukuru: web: serving (\S+)$`)

// syncBuf is the stderr of a run: written by the node's goroutines, read by the test.
type syncBuf struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// fixedToken is the static token every test node runs with: a known 32-char value, so
// "the token never reached stderr" is a real assertion and never a vacuous one. The Node
// mints nothing, so a test that wants no token overrides it with "".
const fixedToken = "aB_-aB_-aB_-aB_-aB_-aB_-aB_-aB_-"

// node is one run() on its own goroutine; the test cancels its ctx the way a signal would.
type node struct {
	t      *testing.T
	out    *syncBuf
	tok    string // TSUKURU_TOKEN this run was given, read back for url()'s shim
	in     io.WriteCloser
	cancel context.CancelFunc
	done   chan struct{}
	code   int
}

// start configures the process environment (fake provider, random loopback port,
// fresh DB path, the fixed static token) with overrides on top, and runs the node.
func start(t *testing.T, env map[string]string) *node {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	return startOn(t, env, ctx, cancel)
}

// startOn is start on a context the test made, so a test that has to act from inside
// run() can reach that run's cancellation. The per-command recovery hook is the one thing
// that needs it: a signal sent from the test goroutine lands whenever it lands, which is
// not "between two commits".
func startOn(t *testing.T, env map[string]string, ctx context.Context, cancel context.CancelFunc) *node {
	t.Helper()
	all := map[string]string{
		"TSUKURU_PROVIDER": "fake", "TSUKURU_ADDR": "127.0.0.1:0", "TSUKURU_TOKEN": fixedToken,
		"TSUKURU_ALLOWED_ORIGINS": "", "TSUKURU_DB_PATH": filepath.Join(t.TempDir(), "sub", "tsukuru.db"),
		"TSUKURU_WEB_DIR": "",
	}
	maps.Copy(all, env)
	for k, v := range all {
		t.Setenv(k, v)
	}
	n := &node{t: t, out: &syncBuf{}, tok: all["TSUKURU_TOKEN"], cancel: cancel, done: make(chan struct{})}
	in, inW := io.Pipe()
	n.in = inW
	go func() { n.code = run(ctx, n.out, in); close(n.done) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-n.done:
		case <-time.After(10 * time.Second):
		}
		inW.Close() // EOF ends pairLoop, so no goroutine outlives the test
		in.Close()
	})
	return n
}

// exit waits for run to return on its own (or after cancel) and returns its code.
func (n *node) exit() int {
	n.t.Helper()
	select {
	case <-n.done:
		return n.code
	case <-time.After(10 * time.Second):
		n.t.Fatalf("run did not return; stderr:\n%s", n.out)
		return -1
	}
}

// waitBound is how long a test waits for a condition. A node prints its lines in about
// 0.1 s on an idle machine, but the loaded Windows CI runner took past 5 s; a node that
// returned ends the wait at once (node.eventually), so the bound only costs time on a hang.
const waitBound = 30 * time.Second

// waitFor polls ok until it holds, done is closed, or bound elapses. The check after done
// is final, so a line printed just before run returned still counts.
func waitFor(bound time.Duration, done <-chan struct{}, ok func() bool) error {
	for end := time.Now().Add(bound); !ok(); time.Sleep(10 * time.Millisecond) {
		select {
		case <-done:
			if ok() {
				return nil
			}
			return errors.New("run returned before the condition was met")
		default:
		}
		if time.Now().After(end) {
			return fmt.Errorf("condition not met within %s", bound)
		}
	}
	return nil
}

func eventually(t *testing.T, ok func() bool) {
	t.Helper()
	if err := waitFor(waitBound, nil, ok); err != nil {
		t.Fatal(err)
	}
}

// eventually waits on this node's output: it fails as soon as run returns, with its stderr.
func (n *node) eventually(ok func() bool) {
	n.t.Helper()
	if err := waitFor(waitBound, n.done, ok); err != nil {
		n.t.Fatalf("%v (exit %d); stderr:\n%s", err, n.code, n.out)
	}
}

// newService wires the node's own secrets into the service so they are scrubbed from
// permission payloads before the append-only log sees them.
func TestNewServiceWiresSecrets(t *testing.T) {
	const staticToken = "static-token-secret"
	const openCodePassword = "open-code-password-secret"
	t.Setenv("TSUKURU_TOKEN", staticToken)
	t.Setenv("TSUKURU_OPENCODE_PASSWORD", openCodePassword)
	t.Setenv("TSUKURU_EXPO_ACCESS_TOKEN", "expo-access-secret")

	st, err := events.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	creds, err := api.NewCreds(t.Context(), st, nil)
	if err != nil {
		t.Fatal(err)
	}

	svc := newService(st, fake.New(), creds)
	want := []string{staticToken, openCodePassword, creds.Code(), "expo-access-secret"}
	if !slices.Equal(svc.Secrets, want) {
		t.Fatalf("Secrets = %v, want %v", svc.Secrets, want)
	}
}

// open waits for the startup line and returns the URL it printed, verbatim: the Node puts
// no token there any more.
func (n *node) open() string {
	var m []string
	n.eventually(func() bool { m = urlRe.FindStringSubmatch(n.out.String()); return m != nil })
	return m[1]
}

// url is open() plus the "#token="<token> tail the older call sites cut, so their
// `strings.Cut(n.url(), "/#token=")` keeps yielding the token this run authenticates with.
// The Node never prints it; the test hands it over from its own environment. Deliberate
// debt (design 13): migrate those sites to open()/tok when they next need an edit.
func (n *node) url() string { return n.open() + "#token=" + n.tok }

// callRes is call with the response headers kept, for the ones a test has to read.
func callRes(t *testing.T, method, url, token, body string) (int, http.Header, string) {
	t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, res.Header.Clone(), string(b)
}

func call(t *testing.T, method, url, token, body string) (int, string) {
	t.Helper()
	code, _, b := callRes(t, method, url, token, body)
	return code, b
}

func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

// refused reports that nothing accepts connections on addr.
func refused(addr string) bool {
	c, err := net.DialTimeout("tcp", addr, 3*time.Second)
	if err == nil {
		c.Close()
	}
	return err != nil
}

// swapProvider makes f's provider the Node's only member, named "fake" like the provider
// the environment selects.
func swapProvider(t *testing.T, f func() (provider.Provider, error)) {
	t.Helper()
	swapMembers(t, func() ([]provider.Member, error) {
		p, err := f()
		if err != nil {
			return nil, err
		}
		return []provider.Member{{Name: "fake", P: p}}, nil
	})
}

// swapMembers makes f's members the Node's Router, built with the options Run passes.
func swapMembers(t *testing.T, f func() ([]provider.Member, error)) {
	t.Helper()
	old := newProvider
	newProvider = func(opts provider.RouterOptions) (*provider.Router, error) {
		ms, err := f()
		if err != nil {
			return nil, err
		}
		return provider.NewRouter(ms, opts), nil
	}
	t.Cleanup(func() { newProvider = old })
}

// approvals lists the pending approval session ids through the real API.
func approvals(t *testing.T, base, token string) (ids []string) {
	t.Helper()
	_, body := call(t, "GET", base+"/api/v1/approvals", token, "")
	var r struct {
		Approvals []struct {
			SessionID string `json:"session_id"`
		}
	}
	json.Unmarshal([]byte(body), &r)
	for _, a := range r.Approvals {
		ids = append(ids, a.SessionID)
	}
	return ids
}

func TestRunFake(t *testing.T) {
	n := start(t, nil)
	base, tok := strings.TrimSuffix(n.open(), "/"), n.tok
	api := base + "/api/v1"
	if code, _ := call(t, "GET", api+"/approvals", "", ""); code != 401 {
		t.Errorf("no token: status %d, want 401", code)
	}
	if code, _ := call(t, "GET", api+"/approvals", tok, ""); code != 200 {
		t.Errorf("token: status %d, want 200", code)
	}
	// The Service is wired: a prompt makes the fake ask, Run ingests it, the API lists it. The
	// session is listed first, as a client does: the listing tells the Node whose it is.
	sessions(t, base, tok)
	if code, _ := call(t, "POST", api+"/sessions/ses_demo/prompt", tok, `{"text":"hi"}`); code != 202 {
		t.Fatalf("prompt: status %d, want 202", code)
	}
	eventually(t, func() bool { return len(approvals(t, base, tok)) == 1 })
	if ids := approvals(t, base, tok); ids[0] != "ses_demo" {
		t.Errorf("approval session %q, want ses_demo", ids[0])
	}
	if c := strings.Count(n.out.String(), tok); c != 0 {
		t.Errorf("token appears %d times on stderr, want 0 (a token is never printed)", c)
	}
	n.cancel()
	if code := n.exit(); code != 0 {
		t.Errorf("exit %d after cancel, want 0; stderr:\n%s", code, n.out)
	}
	if !refused(strings.TrimPrefix(base, "http://")) {
		t.Error("still listening after exit")
	}
}

// secretRe is what a minted token looked like on stderr: a base64url run long enough that
// no path, port or code can match it.
var secretRe = regexp.MustCompile(`[A-Za-z0-9_-]{32,}`)

// TestNoGeneratedToken: with no TSUKURU_TOKEN the Node mints nothing, so the pairing code
// is the only way in. N1, N2, N3.
func TestNoGeneratedToken(t *testing.T) {
	t.Run("does not print TSUKURU_TOKEN on startup", func(t *testing.T) {
		n := start(t, map[string]string{"TSUKURU_TOKEN": ""})
		u := n.open()
		if !strings.HasSuffix(u, "/") || strings.ContainsAny(u, "#") {
			t.Errorf("open line %q must end at the path, with no fragment", u)
		}
		base, code := n.pair() // the code line is still printed, so pairing works
		if base+"/" != u {
			t.Errorf("pair base %q and open line %q name different hosts", base, u)
		}
		if s := n.out.String(); strings.Contains(s, "token=") {
			t.Errorf("a token reached stderr:\n%s", s)
		}
		if m := secretRe.FindString(n.out.String()); m != "" {
			t.Errorf("stderr carries a %d-char secret-looking value %q:\n%s", len(m), m, n.out)
		}
		api := base + "/api/v1"
		if sc, body := call(t, "GET", api+"/node", "", ""); sc != 401 || !strings.Contains(body, "unauthorized") {
			t.Errorf("no Authorization: %d %q, want 401 unauthorized", sc, body)
		}
		// An explicitly empty bearer must not authenticate either.
		req, _ := http.NewRequest("GET", api+"/node", nil)
		req.Header.Set("Authorization", "Bearer ")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != 401 {
			t.Errorf(`"Bearer " with no token: %d, want 401`, res.StatusCode)
		}
		st, _, cred := exchange(t, base, code)
		if st != 201 {
			t.Fatalf("exchange: %d, want 201", st)
		}
		if c, _ := call(t, "GET", api+"/node", cred, ""); c != 200 {
			t.Errorf("credential without a static token: %d, want 200", c)
		}
	})
}

func TestRunEnvTokenNotPrinted(t *testing.T) {
	tok := strings.Repeat("aB_-", 8) // exactly 32 chars: the shortest accepted
	n := start(t, map[string]string{"TSUKURU_TOKEN": tok})
	u := n.open()
	if !strings.HasSuffix(u, "/") || strings.Contains(u, "#") {
		t.Errorf("URL %q must end at the path with no fragment", u)
	}
	if code, _ := call(t, "GET", u+"api/v1/approvals", tok, ""); code != 200 {
		t.Errorf("env token rejected: %d", code)
	}
	if code, _ := call(t, "GET", u+"api/v1/approvals", strings.Repeat("x", 32), ""); code != 401 {
		t.Errorf("wrong token: %d, want 401", code)
	}
	eventually(t, func() bool { return strings.Contains(n.out.String(), "path=/api/v1/approvals") }) // request logs exist, so the next check is not vacuous
	if strings.Contains(n.out.String(), tok) {
		t.Errorf("supplied token leaked to stderr:\n%s", n.out)
	}
}

// webFixture is a built client: an index plus one nested asset, the smallest thing
// that proves both the root and a subdirectory are served through the real os.Root.
func webFixture(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "assets"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"index.html":    "<!doctype html><title>tsukuru</title><div id=root></div>",
		"assets/app.js": "export const x = 1",
	} {
		if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(name)), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// boundPort reads the port off the printed startup URL, so no test assumes which one
// the listener took (TSUKURU_ADDR is 127.0.0.1:0 in every run here).
func boundPort(t *testing.T, u string) string {
	t.Helper()
	host, ok := strings.CutPrefix(u, "http://")
	if !ok {
		t.Fatalf("startup URL %q is not an http:// URL", u)
	}
	_, port, ok := strings.Cut(host, ":")
	if !ok {
		t.Fatalf("startup URL %q carries no port", u)
	}
	if i := strings.IndexByte(port, '/'); i >= 0 {
		port = port[:i]
	}
	return port
}

// webRefused runs a node whose TSUKURU_WEB_DIR must be refused and asserts the whole
// refusal contract at once: every invalid row is the same contract, so it lives here.
// The token is a known value, so "the token never reached stderr" is not vacuous.
func webRefused(t *testing.T, dir string) {
	t.Helper()
	const tok = "aB_-aB_-aB_-aB_-aB_-aB_-aB_-aB_-" // exactly 32 chars: valid, so it would be used
	addr, db := freeAddr(t), filepath.Join(t.TempDir(), "sub", "tsukuru.db")
	n := start(t, map[string]string{
		"TSUKURU_WEB_DIR": dir, "TSUKURU_ADDR": addr, "TSUKURU_DB_PATH": db, "TSUKURU_TOKEN": tok,
	})
	if code := n.exit(); code != 2 {
		t.Fatalf("exit %d for TSUKURU_WEB_DIR=%q, want 2; stderr:\n%s", code, dir, n.out)
	}
	out := n.out.String()
	if !strings.Contains(out, "TSUKURU_WEB_DIR") {
		t.Errorf("the refusal does not name TSUKURU_WEB_DIR:\n%s", out)
	}
	if strings.Contains(out, tok) || strings.Contains(out, "#token=") {
		t.Errorf("the token reached stderr on the refusal path:\n%s", out)
	}
	if !refused(addr) {
		t.Errorf("something listens on %s after the refusal, so a listener was started", addr)
	}
	if _, err := os.Stat(filepath.Dir(db)); err == nil {
		t.Errorf("the DB dir was created before TSUKURU_WEB_DIR was refused")
	}
	if _, err := os.Stat(db); err == nil {
		t.Errorf("the DB file %s was created before TSUKURU_WEB_DIR was refused", db)
	}
}

func TestRunWebDirMissingExit2(t *testing.T) {
	webRefused(t, filepath.Join(t.TempDir(), "no-such-dist"))
}

func TestRunWebDirIsFileExit2(t *testing.T) {
	f := filepath.Join(t.TempDir(), "dist.txt")
	if err := os.WriteFile(f, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	webRefused(t, f)
}

func TestRunWebDirNoIndexExit2(t *testing.T) {
	t.Run("no index.html", func(t *testing.T) { webRefused(t, t.TempDir()) })
	t.Run("index.html is a directory", func(t *testing.T) { // Stat succeeds; only IsRegular refuses it
		d := t.TempDir()
		if err := os.Mkdir(filepath.Join(d, "index.html"), 0o700); err != nil {
			t.Fatal(err)
		}
		webRefused(t, d)
	})
}

// TestRunWebDirEmptyIsUnset: an empty value is not a path, it is the absence of one.
// The chain must be byte for byte the slice 3a one, down to the envelope.
func TestRunWebDirEmptyIsUnset(t *testing.T) {
	n := start(t, map[string]string{"TSUKURU_WEB_DIR": ""})
	base, tok, _ := strings.Cut(n.url(), "/#token=")
	code, body := call(t, "GET", base+"/", tok, "")
	if code != 404 || strings.TrimSpace(body) != `{"error":{"code":"not_found","message":"no such route"}}` {
		t.Errorf("GET / with an empty TSUKURU_WEB_DIR: %d %q, want the slice 3a 404 envelope", code, body)
	}
	if strings.Contains(n.out.String(), "web: serving") {
		t.Errorf("a serving line was printed for an unset web dir:\n%s", n.out)
	}
}

// TestRunWebDirRelative: the printed path must be genuinely absolute, so a reader of
// stderr is never left guessing what the served tree is.
func TestRunWebDirRelative(t *testing.T) {
	const tok = "cD_9cD_9cD_9cD_9cD_9cD_9cD_9cD_9"
	dir := webFixture(t)
	t.Chdir(dir)
	n := start(t, map[string]string{"TSUKURU_WEB_DIR": ".", "TSUKURU_TOKEN": tok})

	if code, body := call(t, "GET", n.url(), "", ""); code != 200 {
		t.Fatalf("GET / for a relative web dir: %d %q, want 200", code, body)
	}
	m := webServingRe.FindStringSubmatch(n.out.String())
	if m == nil {
		t.Fatalf("no %q line; stderr:\n%s", "web: serving", n.out)
	}
	if !filepath.IsAbs(m[1]) {
		t.Errorf("the served path %q is not absolute", m[1])
	}
	if _, err := os.Stat(filepath.Join(m[1], "index.html")); err != nil {
		t.Errorf("the served path %q is not the fixture: %v", m[1], err)
	}
	if strings.Contains(n.out.String(), tok) {
		t.Errorf("the token reached stderr:\n%s", n.out)
	}
}

// TestRunServesWeb: the whole wiring through the real listener — a public client whose
// CSP names the port actually bound, and an API that still needs the token.
func TestRunServesWeb(t *testing.T) {
	dir := webFixture(t)
	n := start(t, map[string]string{"TSUKURU_WEB_DIR": dir})
	base, tok, _ := strings.Cut(n.url(), "/#token=")
	p := boundPort(t, base)

	t.Run("the client is public without a token", func(t *testing.T) {
		// This is also what pins Config.Port to the BOUND port: hostOK checks the Host
		// against that same number, so a configured port 403s every request before the
		// static handler is ever reached.
		code, _, body := callRes(t, "GET", base+"/", "", "")
		if code != 200 || !strings.Contains(body, "id=root") {
			t.Fatalf("GET / without a token: %d %q, want 200 with the index", code, body)
		}
	})
	t.Run("the CSP names the bound port", func(t *testing.T) {
		// P is parsed from the printed URL, never assumed. This pins the CSP's input, not
		// the wiring above (a wrong Port never gets this far, it 403s).
		_, h, _ := callRes(t, "GET", base+"/", "", "")
		want := "default-src 'self'; connect-src 'self' ws://127.0.0.1:" + p + " ws://localhost:" + p + " ws://[::1]:" + p +
			"; object-src 'none'; base-uri 'none'; frame-ancestors 'none'"
		if got := h.Get("Content-Security-Policy"); got != want {
			t.Errorf("bound port %s:\n got %q\nwant %q", p, got, want)
		}
	})
	t.Run("a nested asset is served", func(t *testing.T) {
		code, h, _ := callRes(t, "GET", base+"/assets/app.js", "", "")
		if code != 200 || h.Get("Content-Type") != "text/javascript; charset=utf-8" {
			t.Errorf("GET /assets/app.js: %d %q, want 200 text/javascript", code, h.Get("Content-Type"))
		}
	})
	t.Run("the API still needs the token", func(t *testing.T) {
		if code, _ := call(t, "GET", base+"/api/v1/sessions", "", ""); code != 401 {
			t.Errorf("without a token: %d, want 401", code)
		}
		if code, body := call(t, "GET", base+"/api/v1/sessions", tok, ""); code != 200 {
			t.Errorf("with the token: %d %q, want 200", code, body)
		}
	})

	n.cancel()
	if code := n.exit(); code != 0 {
		t.Errorf("exit %d after cancel, want 0; stderr:\n%s", code, n.out)
	}
	if !refused(strings.TrimPrefix(base, "http://")) {
		t.Error("still listening after exit")
	}
}

// TestRunSeedsDemoSession: the fake starts with one session so the client has something
// to open. It is seeded once, at provider construction: an Ask for the very same id must
// not grow the list, or every request would carry a new duplicate.
func TestRunSeedsDemoSession(t *testing.T) {
	want := provider.Session{ID: "ses_demo", ProjectID: "fake", Directory: ".", Title: "demo", Provider: "fake"}
	n := start(t, nil)
	base, tok, _ := strings.Cut(n.url(), "/#token=")

	if got := sessions(t, base, tok); len(got) != 1 || got[0] != want {
		t.Fatalf("GET /sessions = %+v, want exactly [%+v]", got, want)
	}
	if code, _ := call(t, "POST", base+"/api/v1/sessions/ses_demo/prompt", tok, `{"text":"hi"}`); code != 202 {
		t.Fatalf("prompt on the demo session: %d, want 202", code)
	}
	eventually(t, func() bool { return len(approvals(t, base, tok)) == 1 }) // the Ask really ran
	if got := sessions(t, base, tok); len(got) != 1 || got[0] != want {
		t.Errorf("after an Ask on ses_demo: %+v, want still exactly [%+v]", got, want)
	}
}

// sessions decodes GET /sessions, so a test reads exactly what the client sees.
func sessions(t *testing.T, base, token string) []provider.Session {
	t.Helper()
	_, body := call(t, "GET", base+"/api/v1/sessions", token, "")
	var r struct {
		Sessions []provider.Session `json:"sessions"`
	}
	if err := json.Unmarshal([]byte(body), &r); err != nil {
		t.Fatalf("decoding %q: %v", body, err)
	}
	return r.Sessions
}

func TestLoopbackAddr(t *testing.T) {
	for addr, ok := range map[string]bool{
		"127.0.0.1:7878": true, "127.0.0.1:0": true, "[::1]:7878": true, // exactly the hosts the API's Host allowlist knows
		"127.5.5.5:1": false, "127.0.0.2:1": false, "[::ffff:127.0.0.1]:1": false, "[0:0:0:0:0:0:0:1]:1": false, // loopback, but the printed URL would 403
		"0.0.0.0:7878": false, "192.168.1.5:7878": false, "[::]:0": false, "localhost:7878": false,
		":0": false, "garbage": false, "127.0.0.1": false, "[fe80::1%eth0]:1": false,
	} {
		if err := loopbackAddr(addr); (err == nil) != ok {
			t.Errorf("loopbackAddr(%q) = %v, want ok=%v", addr, err, ok)
		}
	}
}

// configRefused runs a node that must exit 2 before touching anything.
func configRefused(t *testing.T, env map[string]string) *node {
	t.Helper()
	called := false
	swapProvider(t, func() (provider.Provider, error) { called = true; return fake.New(), nil })
	db := filepath.Join(t.TempDir(), "sub", "tsukuru.db")
	env["TSUKURU_DB_PATH"] = db
	n := start(t, env)
	if code := n.exit(); code != 2 {
		t.Fatalf("exit %d, want 2; stderr:\n%s", code, n.out)
	}
	if called {
		t.Error("provider was built before the config was refused")
	}
	if _, err := os.Stat(filepath.Dir(db)); err == nil {
		t.Error("DB dir created before the config was refused")
	}
	if urlRe.MatchString(n.out.String()) {
		t.Errorf("a URL was printed:\n%s", n.out)
	}
	return n
}

func TestRunNonLoopbackExit2(t *testing.T) {
	for _, addr := range []string{"0.0.0.0:0", "localhost:7878"} {
		t.Run(addr, func(t *testing.T) { configRefused(t, map[string]string{"TSUKURU_ADDR": addr}) })
	}
}

func TestRunBadTokenExit2(t *testing.T) {
	for _, tok := range []string{"short", strings.Repeat("a", 31), strings.Repeat("a", 31) + "+", strings.Repeat("a", 32) + "\n"} {
		t.Run(tok, func(t *testing.T) {
			n := configRefused(t, map[string]string{"TSUKURU_TOKEN": tok})
			if strings.Contains(n.out.String(), tok) {
				t.Errorf("the refused token was echoed:\n%s", n.out)
			}
		})
	}
}

func TestRunAllowedOrigins(t *testing.T) {
	const ui = "http://ui.example:5173"
	for env, want := range map[string]int{"": 403, ui: 200, "http://other.example, " + ui: 200} {
		t.Run("allowed="+env, func(t *testing.T) {
			n := start(t, map[string]string{"TSUKURU_ALLOWED_ORIGINS": env})
			base, tok, _ := strings.Cut(n.url(), "/#token=")
			req, _ := http.NewRequest("GET", base+"/api/v1/approvals", nil)
			req.Header.Set("Authorization", "Bearer "+tok)
			req.Header.Set("Origin", ui)
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			res.Body.Close()
			if res.StatusCode != want {
				t.Errorf("Origin %s with TSUKURU_ALLOWED_ORIGINS=%q: status %d, want %d", ui, env, res.StatusCode, want)
			}
		})
	}
}

// TestRunInvalidOriginExits2: one bad entry refuses startup (the format rules live in
// config's table); the reason names the entry, and nothing is created, bound or printed.
func TestRunInvalidOriginExits2(t *testing.T) {
	for _, bad := range []string{"*", "http://ui.example:80", "HTTP://ui.example"} {
		t.Run(bad, func(t *testing.T) {
			const tok = "aB_-aB_-aB_-aB_-aB_-aB_-aB_-aB_-"
			addr := freeAddr(t)
			n := configRefused(t, map[string]string{
				"TSUKURU_ALLOWED_ORIGINS": "http://ok.example," + bad, "TSUKURU_ADDR": addr, "TSUKURU_TOKEN": tok,
			})
			out := n.out.String()
			if !strings.Contains(out, "TSUKURU_ALLOWED_ORIGINS") || !strings.Contains(out, bad) {
				t.Errorf("the refusal does not name the variable and the entry %q:\n%s", bad, out)
			}
			if strings.Contains(out, tok) || strings.Contains(out, "#token=") {
				t.Errorf("the token reached stderr on the refusal path:\n%s", out)
			}
			if !refused(addr) {
				t.Errorf("something listens on %s after the refusal", addr)
			}
		})
	}
}

// dbFile is a fresh DB path whose directory does not exist yet.
func dbFile(t *testing.T) string { return filepath.Join(t.TempDir(), "sub", "tsukuru.db") }

func TestRunCreatesDBFile0600(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permission bits do not exist on Windows; the ubuntu CI job enforces this")
	}
	db := dbFile(t)
	n := start(t, map[string]string{"TSUKURU_DB_PATH": db})
	n.url()
	fi, err := os.Stat(db)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("DB file mode %v, want 0600", fi.Mode().Perm())
	}
}

func TestRunExistingDBFileLeftAlone(t *testing.T) {
	db := dbFile(t)
	if err := os.MkdirAll(filepath.Dir(db), 0o700); err != nil {
		t.Fatal(err)
	}
	st, err := events.Open(db) // a real DB holding one row: a truncating create would lose it
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Append(context.Background(), nil, events.Event{TS: time.Now().UTC().Format(time.RFC3339Nano), Type: "test.seed", Payload: []byte(`{}`)}); err != nil {
		t.Fatal(err)
	}
	st.Close()
	if err := os.Chmod(db, 0o644); err != nil {
		t.Fatal(err)
	}
	n := start(t, map[string]string{"TSUKURU_DB_PATH": db})
	n.url() // an existing file must not stop startup
	n.cancel()
	n.exit()
	if !slices.Contains(logLines(t, db), "test.seed") {
		t.Error("the existing DB lost its row: the file was recreated or truncated")
	}
	if runtime.GOOS == "windows" {
		return // chmod is a no-op there, so the mode cannot be observed; ubuntu CI enforces it
	}
	fi, err := os.Stat(db)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o644 {
		t.Errorf("existing DB file mode %v, want it left at 0644", fi.Mode().Perm())
	}
}

func TestRunDBFileCreateFailureExits1(t *testing.T) {
	db := t.TempDir() // a directory: the file cannot be created at that path
	addr := freeAddr(t)
	n := start(t, map[string]string{"TSUKURU_DB_PATH": db, "TSUKURU_ADDR": addr})
	if code := n.exit(); code != 1 {
		t.Fatalf("exit %d, want 1; stderr:\n%s", code, n.out)
	}
	if out := n.out.String(); !strings.Contains(out, "db file") {
		t.Errorf("the reason does not say 'db file' (the store, not the pre-create, failed?):\n%s", out)
	}
	if urlRe.MatchString(n.out.String()) || !refused(addr) {
		t.Errorf("something was printed or bound after the failure:\n%s", n.out)
	}
}

func TestRunOpenCodeBadURLExit2(t *testing.T) {
	db := filepath.Join(t.TempDir(), "sub", "tsukuru.db")
	n := start(t, map[string]string{
		"TSUKURU_PROVIDER": "opencode", "TSUKURU_OPENCODE_URL": "http://example.com:4096", "TSUKURU_DB_PATH": db,
	})
	if code := n.exit(); code != 2 {
		t.Errorf("exit %d for a plain-http non-loopback OpenCode URL, want 2; stderr:\n%s", code, n.out)
	}
	if _, err := os.Stat(filepath.Dir(db)); err == nil {
		t.Error("DB dir created before the provider config was refused")
	}
}

// An OpenCode that is not listening no longer stops the Node: it binds and serves, lists
// opencode unavailable, and never logs the address it could not reach.
func TestRunOpenCodeDownStillServes(t *testing.T) {
	ocAddr := freeAddr(t)
	n := start(t, map[string]string{"TSUKURU_PROVIDER": "opencode", "TSUKURU_OPENCODE_URL": "http://" + ocAddr})
	if got := providerStates(t, n); got["opencode"] != "unavailable/not reachable" {
		t.Errorf("providers = %v, want opencode unavailable", got)
	}
	if s := n.out.String(); strings.Contains(s, ocAddr) || strings.Contains(s, fixedToken) {
		t.Errorf("the address or the token was printed:\n%s", s)
	}
}

// A real OpenCode adapter against a server outside both supported ranges is refused by the
// version gate: the Node still serves with opencode unavailable, and its log carries the
// fixed line only, never the URL or the password.
func TestRunRefusedProviderIsUnavailable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"healthy":true,"version":"3.0.0"}`))
	}))
	defer srv.Close()
	swapMembers(t, func() ([]provider.Member, error) {
		p, err := opencode.New(opencode.NewConfig(srv.URL, "s3cret"))
		return []provider.Member{{Name: "opencode", P: p}}, err
	})
	n := start(t, nil)
	if got := providerStates(t, n); got["opencode"] != "unavailable/unsupported version" {
		t.Errorf("providers = %v, want opencode unavailable for its version", got)
	}
	out := n.out.String()
	if !strings.Contains(out, `msg="provider unavailable" provider=opencode reason="unsupported version"`) {
		t.Errorf("the unavailable line is missing:\n%s", out)
	}
	for _, bad := range []string{strings.TrimPrefix(srv.URL, "http://"), "s3cret", "3.0.0"} {
		if strings.Contains(out, bad) {
			t.Errorf("output contains %q:\n%s", bad, out)
		}
	}
}

// A real OpenCode adapter against an in-range 2.x server is accepted: the Node binds and
// prints its open and pair lines, and the OpenCode password never reaches the output.
func TestRunOpenCodeV2Accepted(t *testing.T) {
	stub := ocstub.NewV2("s3cret")
	defer stub.Close()
	swapProvider(t, func() (provider.Provider, error) {
		return opencode.New(opencode.NewConfig(stub.URL(), "s3cret"))
	})
	n := start(t, map[string]string{"TSUKURU_ADDR": freeAddr(t)})
	n.open()
	n.eventually(func() bool { return strings.Contains(n.out.String(), "tsukuru: pair") })
	if s := n.out.String(); strings.Contains(s, "s3cret") || strings.Contains(s, "msg=provider") {
		t.Errorf("unexpected output:\n%s", s)
	}
}

// probe answers Connect only after checking whether anything listens on addr.
type probe struct {
	*fake.Fake
	onConnect func()
}

func (p probe) Connect(ctx context.Context) (<-chan provider.Event, error) {
	p.onConnect()
	return p.Fake.Connect(ctx)
}

func TestRunConnectBeforeListen(t *testing.T) {
	addr := freeAddr(t)
	var listeningDuringConnect bool
	swapProvider(t, func() (provider.Provider, error) {
		return probe{fake.New(), func() { listeningDuringConnect = !refused(addr) }}, nil
	})
	n := start(t, map[string]string{"TSUKURU_ADDR": addr})
	n.url()
	if listeningDuringConnect {
		t.Error("the port was bound while the provider was still connecting")
	}
	if refused(addr) {
		t.Error("nothing listens after startup") // the probe must be able to tell the two apart
	}
}

// --- startup recovery ---------------------------------------------------------

// stranded writes one permission asked plus a REQUESTED→ACCEPTED→DISPATCHED chain into
// path: the log a crash between the provider reply and the next event leaves behind. It
// goes through the real Store.Append, so a fixture the production code could never read
// is impossible.
func stranded(t *testing.T, path, session, pid, cmdID string) {
	t.Helper()
	strandedFor(t, path, "fake", session, pid, cmdID)
}

// strandedFor is stranded with every row tagged as member prov's, the way the Node writes
// them: the Router seeds the session's owner from the log, so recovery knows whose it is.
func strandedFor(t *testing.T, path, prov, session, pid, cmdID string) {
	t.Helper()
	st, err := events.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	ts := time.Now().UTC().Format(time.RFC3339Nano)
	put := func(e events.Event) {
		t.Helper()
		if _, err := st.Append(ctx, nil, e); err != nil {
			t.Fatal(err)
		}
	}
	put(events.Event{TS: ts, Type: "provider.permission.asked", SessionID: session, Provider: prov,
		Payload: []byte(`{"session_id":"` + session + `","permission_id":"` + pid + `"}`)})
	for _, state := range []string{"REQUESTED", "ACCEPTED", "DISPATCHED"} {
		b, err := json.Marshal(map[string]any{"command_id": cmdID, "kind": "reply_permission",
			"state": state, "permission_id": pid})
		if err != nil {
			t.Fatal(err)
		}
		put(events.Event{TS: ts, Type: "command.transitioned", SessionID: session, CorrelationID: cmdID, Provider: prov, Payload: b})
	}
}

// logLine is one row as logLines and eventLines both report it, so a row read off disk
// and the same row read through the API compare equal.
func logLine(t *testing.T, e events.Event) string {
	t.Helper()
	if e.Type != "command.transitioned" {
		return e.Type
	}
	var p struct{ State string }
	if err := json.Unmarshal(e.Payload, &p); err != nil {
		t.Fatalf("row %d is not a transition payload: %v", e.Seq, err)
	}
	return e.CorrelationID + " command.transitioned:" + p.State
}

// logLines is the whole log on disk. Only safe with no node running: the node holds its
// own connection, and one connection may be a write at a time.
func logLines(t *testing.T, path string) []string {
	t.Helper()
	st, err := events.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	evs, err := st.Read(context.Background(), 0)
	if err != nil {
		t.Fatal(err)
	}
	out := []string{}
	for _, e := range evs {
		out = append(out, logLine(t, e))
	}
	return out
}

// eventLines is logLines read through the real GET /events endpoint.
func eventLines(t *testing.T, body string) []string {
	t.Helper()
	var r struct {
		Events []events.Event `json:"events"`
	}
	if err := json.Unmarshal([]byte(body), &r); err != nil {
		t.Fatalf("decoding the events page %q: %v", body, err)
	}
	out := []string{}
	for _, e := range r.Events {
		out = append(out, logLine(t, e))
	}
	return out
}

// gatedTruth holds the truth queries until released, so a test can look at the node while
// recovery is in flight. It honours ctx, so a cancelled boot is never stuck in here.
type gatedTruth struct {
	*fake.Fake
	entered chan struct{}
	release chan struct{}
}

func (g *gatedTruth) UnresolvedPermissions(ctx context.Context) ([]string, error) {
	select {
	case g.entered <- struct{}{}:
	default:
	}
	select {
	case <-g.release:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return g.Fake.UnresolvedPermissions(ctx)
}

// awaitingTruth waits for recovery to reach the provider, and reports whether it did.
func awaitingTruth(t *testing.T, entered chan struct{}) bool {
	t.Helper()
	select {
	case <-entered:
		return true
	case <-time.After(5 * time.Second):
		return false
	}
}

// TestRunRecoversBeforeFirstResponse: no client may observe an unrecovered log. While
// recovery is still waiting on the provider nothing accepts a connection, and the first
// request a client can make already carries the recovery rows.
//
// Deterministic, not a race: the provider gate keeps recovery inside RunRecovery, so the
// listener's absence is observed while it provably cannot yet exist, and the rows are read
// on the first request made after the gate opens — never after a retry or a sleep.
func TestRunRecoversBeforeFirstResponse(t *testing.T) {
	db := filepath.Join(t.TempDir(), "tsukuru.db")
	stranded(t, db, "s1", "p1", "cmd-1")
	addr := freeAddr(t)
	entered, release := make(chan struct{}, 1), make(chan struct{})
	open := sync.OnceFunc(func() { close(release) })
	t.Cleanup(open)
	swapProvider(t, func() (provider.Provider, error) {
		return &gatedTruth{fake.New(), entered, release}, nil
	})

	n := start(t, map[string]string{"TSUKURU_ADDR": addr, "TSUKURU_DB_PATH": db})
	if !awaitingTruth(t, entered) {
		t.Fatalf("recovery never asked the provider for truth; stderr:\n%s", n.out)
	}
	if !refused(addr) {
		t.Fatal("something accepts connections while recovery is still running")
	}
	open()

	base, tok, _ := strings.Cut(n.url(), "/#token=")
	code, body := call(t, "GET", base+"/api/v1/events?from_seq=0", tok, "")
	if code != 200 {
		t.Fatalf("the first GET /events answered %d %q", code, body)
	}
	want := []string{
		"provider.permission.asked",
		"cmd-1 command.transitioned:REQUESTED",
		"cmd-1 command.transitioned:ACCEPTED",
		"cmd-1 command.transitioned:DISPATCHED",
		"cmd-1 command.transitioned:ACKNOWLEDGED",
		"cmd-1 command.transitioned:EXECUTING",
		"cmd-1 command.transitioned:SUCCEEDED",
	}
	if got := eventLines(t, body); !slices.Equal(got, want) {
		t.Fatalf("the first response's rows:\n got %v\nwant %v", got, want)
	}
}

// connectGated answers truth queries only once Connect has run, like the real adapter:
// its truth endpoints are HTTP calls and do not answer before the server is up. The fake
// alone cannot show this, so the ordering recovery depends on is enforced here.
type connectGated struct {
	*fake.Fake
	connected chan struct{}
	once      sync.Once
}

func (c *connectGated) Connect(ctx context.Context) (<-chan provider.Event, error) {
	c.once.Do(func() { close(c.connected) })
	return c.Fake.Connect(ctx)
}

func (c *connectGated) UnresolvedPermissions(ctx context.Context) ([]string, error) {
	select {
	case <-c.connected:
	case <-time.After(2 * time.Second): // a bound, not a hang: a Node that asks too early fails fast
		return nil, errors.New("the provider is not connected")
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return c.Fake.UnresolvedPermissions(ctx)
}

// TestRunRecoversAfterProviderConnect: recovery reconciles against a provider that is
// already connected. A run that asked before Connect could not answer, so the stranded
// command would stay stranded while the Node happily served an unrecovered log.
func TestRunRecoversAfterProviderConnect(t *testing.T) {
	db := filepath.Join(t.TempDir(), "tsukuru.db")
	stranded(t, db, "s1", "p1", "cmd-1")
	g := &connectGated{Fake: fake.New(), connected: make(chan struct{})}
	swapProvider(t, func() (provider.Provider, error) { return g, nil })

	n := start(t, map[string]string{"TSUKURU_DB_PATH": db})
	base, tok, _ := strings.Cut(n.url(), "/#token=")
	code, body := call(t, "GET", base+"/api/v1/events?from_seq=0", tok, "")
	if code != 200 {
		t.Fatalf("GET /events: %d %q", code, body)
	}
	want := []string{
		"provider.permission.asked",
		"cmd-1 command.transitioned:REQUESTED",
		"cmd-1 command.transitioned:ACCEPTED",
		"cmd-1 command.transitioned:DISPATCHED",
		"cmd-1 command.transitioned:ACKNOWLEDGED",
		"cmd-1 command.transitioned:EXECUTING",
		"cmd-1 command.transitioned:SUCCEEDED",
	}
	if got := eventLines(t, body); !slices.Equal(got, want) {
		t.Fatalf("recovery ran against a provider that was not connected:\n got %v\nwant %v", got, want)
	}
}

// TestRunTruthQueryFailureStillServes: recovery trouble caused by the provider must not
// abort startup. The Node binds, serves, logs the skipped reconciliation, and leaves the
// stranded command exactly as it was so the next start can retry it.
func TestRunTruthQueryFailureStillServes(t *testing.T) {
	const boom = "the truth endpoint is down"
	for _, tc := range []struct {
		name   string
		break_ func(*fake.Fake)
	}{
		{"the unresolved-permissions query fails", func(f *fake.Fake) { f.UnresolvedPermissionsErr = errors.New(boom) }},
		{"the session-status query fails", func(f *fake.Fake) { f.SessionStatusMapErr = errors.New(boom) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := filepath.Join(t.TempDir(), "tsukuru.db")
			stranded(t, db, "s1", "p1", "cmd-1")
			f := fake.New()
			tc.break_(f)
			swapProvider(t, func() (provider.Provider, error) { return f, nil })

			n := start(t, map[string]string{"TSUKURU_DB_PATH": db})
			base, tok, _ := strings.Cut(n.url(), "/#token=")
			if code, _ := call(t, "GET", base+"/api/v1/approvals", tok, ""); code != 200 {
				t.Fatalf("the Node stopped serving after a failed truth query: %d; stderr:\n%s", code, n.out)
			}
			code, body := call(t, "GET", base+"/api/v1/events?from_seq=0", tok, "")
			if code != 200 {
				t.Fatalf("GET /events: %d %q", code, body)
			}
			want := []string{
				"provider.permission.asked",
				"cmd-1 command.transitioned:REQUESTED",
				"cmd-1 command.transitioned:ACCEPTED",
				"cmd-1 command.transitioned:DISPATCHED",
			}
			if got := eventLines(t, body); !slices.Equal(got, want) {
				t.Fatalf("the rows after a failed truth query:\n got %v\nwant %v", got, want)
			}
			if out := n.out.String(); !strings.Contains(out, "recovery") || !strings.Contains(out, boom) {
				t.Errorf("the skipped reconciliation was not logged:\n%s", out)
			}
		})
	}
}

// TestRunRefusedConfigRunsNoRecovery: the store is not opened when the config is refused,
// so a command already stranded in an existing log gains no recovery row either.
func TestRunRefusedConfigRunsNoRecovery(t *testing.T) {
	db := filepath.Join(t.TempDir(), "tsukuru.db")
	stranded(t, db, "s1", "p1", "cmd-1")
	before := logLines(t, db)

	n := start(t, map[string]string{"TSUKURU_DB_PATH": db, "TSUKURU_WEB_DIR": t.TempDir()}) // no index.html
	if code := n.exit(); code != 2 {
		t.Fatalf("exit %d, want 2; stderr:\n%s", code, n.out)
	}
	if got := logLines(t, db); !slices.Equal(got, before) {
		t.Fatalf("a refused boot ran recovery:\n got %v\nwant the unchanged %v", got, before)
	}
	if urlRe.MatchString(n.out.String()) {
		t.Errorf("a URL was printed:\n%s", n.out)
	}
}

// TestRunInterruptedRecoveryCompletesNextBoot: a signal arriving while recovery is still
// talking to the provider leaves the log exactly as it was — no command gained a partial
// chain — and the next boot finishes the remainder, adding each command's three rows once.
//
// The interruption lands on the truth query, which is the gate a provider can hold. The
// other required boundary — the signal after the first command is recovered and before the
// second is — is TestRunSigtermBetweenRecoveryCommits below. Every assertion here is a
// plain comparison of two reads, with no sleep and no retry.
func TestRunInterruptedRecoveryCompletesNextBoot(t *testing.T) {
	db := filepath.Join(t.TempDir(), "tsukuru.db")
	stranded(t, db, "s1", "p1", "cmd-1")
	stranded(t, db, "s2", "p2", "cmd-2")
	before := logLines(t, db)

	entered, release := make(chan struct{}, 1), make(chan struct{})
	open := sync.OnceFunc(func() { close(release) })
	t.Cleanup(open)
	swapProvider(t, func() (provider.Provider, error) {
		return &gatedTruth{fake.New(), entered, release}, nil
	})

	n := start(t, map[string]string{"TSUKURU_DB_PATH": db})
	if !awaitingTruth(t, entered) {
		t.Fatalf("recovery never asked the provider for truth; stderr:\n%s", n.out)
	}
	n.cancel() // what run() receives on SIGTERM
	if code := n.exit(); code != 0 {
		t.Fatalf("exit %d after a signal during recovery, want 0; stderr:\n%s", code, n.out)
	}
	if got := logLines(t, db); !slices.Equal(got, before) {
		t.Fatalf("an interrupted recovery left a partial chain:\n got %v\nwant %v", got, before)
	}

	swapProvider(t, func() (provider.Provider, error) { return fake.New(), nil })
	n2 := start(t, map[string]string{"TSUKURU_DB_PATH": db})
	base, tok, _ := strings.Cut(n2.url(), "/#token=")
	code, body := call(t, "GET", base+"/api/v1/events?from_seq=0", tok, "")
	if code != 200 {
		t.Fatalf("GET /events after the restart: %d %q", code, body)
	}
	want := append(slices.Clone(before),
		"cmd-1 command.transitioned:ACKNOWLEDGED", "cmd-1 command.transitioned:EXECUTING", "cmd-1 command.transitioned:SUCCEEDED",
		"cmd-2 command.transitioned:ACKNOWLEDGED", "cmd-2 command.transitioned:EXECUTING", "cmd-2 command.transitioned:SUCCEEDED")
	if got := eventLines(t, body); !slices.Equal(got, want) {
		t.Fatalf("the second boot's rows:\n got %v\nwant %v", got, want)
	}
}

// setAfterRecoveryCommit reaches the unexported setter for the per-command recovery hook.
// The hook cannot travel in a commands _test.go file instead: Go never compiles one into
// the package an importer links against, so a helper declared there is undefined here
// (verified: "undefined: commands.SetX"). Linkname keeps the seam unexported in
// commands.Service while still letting this package drive it, and nothing else in the
// build can reach an unexported field.
//
//go:linkname setAfterRecoveryCommit tsukuru/node/internal/commands.setAfterRecoveryCommit
func setAfterRecoveryCommit(*commands.Service, func())

// TestRunSigtermBetweenRecoveryCommitsCompletesNextBoot: the boundary the spec names — a
// signal arriving after the first stranded command is recovered and before the second is.
// Deterministic, not a race: recovery calls the hook after the first command's transaction
// commits, the hook cancels run()'s own context, and the second command's transaction can
// then only fail. Nothing is polled, slept or retried, and the order is the log's own:
// DispatchedCommands returns the commands by seq, so cmd-1 is the one recovered first.
func TestRunSigtermBetweenRecoveryCommitsCompletesNextBoot(t *testing.T) {
	db := filepath.Join(t.TempDir(), "tsukuru.db")
	stranded(t, db, "s1", "p1", "cmd-1")
	stranded(t, db, "s2", "p2", "cmd-2")
	before := logLines(t, db)

	// The context the node runs on is the test's, so the hook can signal it from inside
	// recovery: run() receiving a cancelled context is what a SIGTERM does to it.
	ctx, cancel := context.WithCancel(context.Background())
	signal := sync.OnceFunc(cancel) // a signal, not a counter
	old := newService
	newService = func(st *events.Store, p provider.Provider, creds *api.Creds) *commands.Service {
		svc := old(st, p, creds)
		setAfterRecoveryCommit(svc, signal)
		return svc
	}
	t.Cleanup(func() { newService = old; cancel() })

	n := startOn(t, map[string]string{"TSUKURU_DB_PATH": db}, ctx, cancel)
	if code := n.exit(); code != 0 {
		t.Fatalf("exit %d after a signal between two recovery commits, want 0; stderr:\n%s", code, n.out)
	}
	// cmd-1 gained its three rows and exactly once; cmd-2 gained nothing at all.
	after := append(slices.Clone(before),
		"cmd-1 command.transitioned:ACKNOWLEDGED", "cmd-1 command.transitioned:EXECUTING", "cmd-1 command.transitioned:SUCCEEDED")
	if got := logLines(t, db); !slices.Equal(got, after) {
		t.Fatalf("the rows the interrupted run left behind:\n got %v\nwant %v", got, after)
	}

	// The next start finishes the remainder and does not touch the command that was
	// already recovered: recovery only scans newest-state-DISPATCHED commands.
	newService = old
	n2 := start(t, map[string]string{"TSUKURU_DB_PATH": db})
	base, tok, _ := strings.Cut(n2.url(), "/#token=")
	code, body := call(t, "GET", base+"/api/v1/events?from_seq=0", tok, "")
	if code != 200 {
		t.Fatalf("GET /events after the restart: %d %q", code, body)
	}
	want := append(slices.Clone(after),
		"cmd-2 command.transitioned:ACKNOWLEDGED", "cmd-2 command.transitioned:EXECUTING", "cmd-2 command.transitioned:SUCCEEDED")
	if got := eventLines(t, body); !slices.Equal(got, want) {
		t.Fatalf("the second boot's rows:\n got %v\nwant %v", got, want)
	}
}

func TestRunListenFailsExit1(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	n := start(t, map[string]string{"TSUKURU_ADDR": l.Addr().String()})
	if code := n.exit(); code != 1 {
		t.Errorf("exit %d on a busy port, want 1; stderr:\n%s", code, n.out)
	}
	if urlRe.MatchString(n.out.String()) {
		t.Errorf("a URL was printed:\n%s", n.out)
	}
}

// TestRunServiceExitIsFatal: Service.Run stops early only when the store fails, and that
// stops the Node. A provider whose stream ends no longer can: the Router marks it
// disconnected and keeps the merged stream open. A trigger makes the next event's write fail.
func TestRunServiceExitIsFatal(t *testing.T) {
	f := fake.New()
	swapProvider(t, func() (provider.Provider, error) { return f, nil })
	path := dbFile(t)
	n := start(t, map[string]string{"TSUKURU_DB_PATH": path})
	n.open()
	if _, err := rawDB(t, path).Exec(`CREATE TRIGGER refuse BEFORE INSERT ON events BEGIN SELECT RAISE(ABORT, 'refused'); END`); err != nil {
		t.Fatal(err)
	}
	f.Ask("s1", "p1")
	if code := n.exit(); code != 1 {
		t.Errorf("exit %d when Service.Run returned before shutdown, want 1", code)
	}
	if !strings.Contains(n.out.String(), "service stopped") {
		t.Errorf("no 'service stopped' line:\n%s", n.out)
	}
}

func TestRunCreatesDBDir0700(t *testing.T) {
	cfg := t.TempDir()
	for _, k := range []string{"APPDATA", "XDG_CONFIG_HOME", "HOME"} {
		t.Setenv(k, cfg)
	}
	ucd, err := os.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(ucd, "tsukuru") // the default location, which does not exist yet
	if _, err := os.Stat(dir); err == nil {
		t.Fatalf("%s exists before the first run", dir)
	}
	n := start(t, map[string]string{"TSUKURU_DB_PATH": ""})
	n.url()
	fi, err := os.Stat(dir)
	if err != nil || !fi.IsDir() {
		t.Fatalf("default DB dir %s not created: %v", dir, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "tsukuru.db")); err != nil {
		t.Errorf("DB file: %v", err)
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm() != 0o700 { // chmod is a no-op on Windows
		t.Errorf("DB dir mode %v, want 0700", fi.Mode().Perm())
	}
}

func TestRunShutdownTimeoutExits1(t *testing.T) {
	old := shutdownTimeout
	shutdownTimeout = 200 * time.Millisecond
	t.Cleanup(func() { shutdownTimeout = old })

	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	f := fake.New()
	f.OnReply = func(fake.Call) ([]provider.Event, error) {
		once.Do(func() { close(entered) })
		<-release // a provider call that outlives the shutdown budget
		return nil, nil
	}
	f.AddSession(provider.Session{ID: "s1"})
	swapProvider(t, func() (provider.Provider, error) { return f, nil })
	db, err := os.MkdirTemp("", "tsukuru-shutdown")
	if err != nil {
		t.Fatal(err)
	}
	// The timeout path leaves the store open, so on Windows the dir may not be removable.
	t.Cleanup(func() { os.RemoveAll(db) })
	n := start(t, map[string]string{"TSUKURU_DB_PATH": filepath.Join(db, "t.db")})
	base, tok, _ := strings.Cut(n.url(), "/#token=")
	sessions(t, base, tok)
	call(t, "POST", base+"/api/v1/sessions/s1/prompt", tok, `{"text":"hi"}`)
	eventually(t, func() bool { return len(approvals(t, base, tok)) == 1 })
	go call2(base+"/api/v1/approvals/p-1/reply", tok)
	<-entered
	t.Cleanup(func() { close(release) }) // runs before start's cleanup, so the handler can finish
	n.cancel()
	if code := n.exit(); code != 1 {
		t.Errorf("exit %d when an in-flight POST outlived the shutdown budget, want 1; stderr:\n%s", code, n.out)
	}
	if !strings.Contains(n.out.String(), "shutdown") {
		t.Errorf("no shutdown line:\n%s", n.out)
	}
}

func TestRunShutdownWithOpenWS(t *testing.T) {
	db := filepath.Join(t.TempDir(), "sub", "tsukuru.db")
	n := start(t, map[string]string{"TSUKURU_DB_PATH": db})
	base, tok, _ := strings.Cut(n.url(), "/#token=")
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(base, "http")+"/api/v1/ws",
		&websocket.DialOptions{Subprotocols: []string{"tsukuru.v1", "bearer." + tok}})
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer c.CloseNow()

	n.cancel()
	// The client is not reading, so it cannot answer the server's close frame: the WS
	// handler stays inside its close handshake, and run must keep waiting for it (the
	// store is closed only after the handlers drained).
	select {
	case <-n.done:
		t.Fatalf("run returned %d while a WS handler was still closing; stderr:\n%s", n.code, n.out)
	case <-time.After(500 * time.Millisecond):
	}
	if _, _, err := c.Read(ctx); websocket.CloseStatus(err) != websocket.StatusGoingAway {
		t.Fatalf("WS read after shutdown: %v, want a 1001 going-away close", err)
	}
	began := time.Now()
	if code := n.exit(); code != 0 {
		t.Errorf("exit %d, want 0; stderr:\n%s", code, n.out)
	}
	if d := time.Since(began); d > 5*time.Second {
		t.Errorf("run took %v to return once the client answered the close", d)
	}
	st, err := events.Open(db) // the store was closed: the file is free again
	if err != nil {
		t.Fatalf("reopening the store after shutdown: %v", err)
	}
	st.Close()
}

func TestCIWorkflowPresent(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "ci.yml"))
	if err != nil {
		t.Fatal(err)
	}
	type step struct {
		Uses string `yaml:"uses"`
		With struct {
			NodeVersion  string `yaml:"node-version"`
			Cache        string `yaml:"cache"`
			CacheDepPath string `yaml:"cache-dependency-path"`
		} `yaml:"with"`
		Run string            `yaml:"run"`
		Dir string            `yaml:"working-directory"`
		Env map[string]string `yaml:"env"`
	}
	var wf struct {
		Jobs map[string]struct {
			RunsOn   string `yaml:"runs-on"`
			Defaults struct {
				Run struct {
					Dir string `yaml:"working-directory"`
				} `yaml:"run"`
			} `yaml:"defaults"`
			Steps []step `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(b, &wf); err != nil {
		t.Fatal(err)
	}
	want := map[string]struct {
		runsOn, dir string
		uses        []string // the only actions a job may use, in order
		runs        []string // a substring of the run steps; order-free
		ordered     []string // nil: unconstrained. Set: exactly these run steps, in this order
		race        bool
	}{
		"go-ubuntu":  {"ubuntu-latest", "node", []string{"actions/checkout", "actions/setup-go"}, []string{"go vet", "gofmt -l", "go mod tidy -diff", "go test"}, nil, true}, // -race needs cgo: Linux only
		"go-windows": {"windows-latest", "node", []string{"actions/checkout", "actions/setup-go"}, []string{"go vet", "go test"}, nil, false},
		"web": {"ubuntu-latest", "web", []string{"actions/checkout", "actions/setup-node"}, nil, []string{
			"npm ci",
			"npm run gen:types && git diff --exit-code -- src/api/schema.d.ts", // the drift gate: the generated types are committed
			"npm run typecheck",
			"npm test",
			"npm run build",
			"npm run test:dist",
		}, false},
		// The desktop app: web build -> embedded copy -> Go checks -> windowed production build. No -race (cgo).
		"desktop-windows": {"windows-latest", "desktop", []string{"actions/checkout", "actions/setup-node", "actions/setup-go"}, []string{
			"go vet ./...", "gofmt -l .", "go test -count=1 ./...", "go mod tidy -diff",
			"go build -tags production -ldflags \"-H windowsgui\" ./...",
			"npm ci", "npm run build", "build.ps1 -SkipWeb -SkipExe",
		}, nil, false},
		// The Expo app: install from the lockfile, typecheck, jest. No device build in CI.
		"mobile": {"ubuntu-latest", "mobile", []string{"actions/checkout", "actions/setup-node"}, []string{
			"npm ci", "npm run typecheck", "npm test",
		}, nil, false},
	}
	if len(wf.Jobs) != len(want) {
		t.Fatalf("%d jobs, want exactly go-ubuntu, go-windows, web, desktop-windows and mobile", len(wf.Jobs))
	}
	if d, ok := wf.Jobs["desktop-windows"]; ok { // the web steps run in web/, the production build runs without cgo
		for _, s := range d.Steps {
			if strings.HasPrefix(s.Run, "npm ") && s.Dir != "web" {
				t.Errorf("desktop-windows: %q runs in %q, want web", s.Run, s.Dir)
			}
			if strings.Contains(s.Run, "-tags production") && s.Env["CGO_ENABLED"] != "0" {
				t.Errorf("desktop-windows: production build has CGO_ENABLED %q, want 0", s.Env["CGO_ENABLED"])
			}
		}
	}
	for name, w := range want {
		job, ok := wf.Jobs[name]
		if !ok {
			t.Errorf("job %s missing", name)
			continue
		}
		if job.RunsOn != w.runsOn || job.Defaults.Run.Dir != w.dir {
			t.Errorf("%s: runs-on %q in %q, want %q in %s", name, job.RunsOn, job.Defaults.Run.Dir, w.runsOn, w.dir)
		}
		var uses, ran []string
		var runs string
		for _, s := range job.Steps {
			if action, _, ok := strings.Cut(s.Uses, "@"); ok {
				uses = append(uses, action) // the table is the allowlist: no other action may appear
				if action == "actions/setup-node" {
					// the cache keys on the lockfile the job installs from: mobile has its own
					lock := "web/package-lock.json"
					if name == "mobile" {
						lock = "mobile/package-lock.json"
					}
					if s.With.NodeVersion != "24" || s.With.Cache != "npm" || s.With.CacheDepPath != lock {
						t.Errorf("%s: setup-node node-version %q cache %q cache-dependency-path %q, want 24, npm and %s",
							name, s.With.NodeVersion, s.With.Cache, s.With.CacheDepPath, lock)
					}
				}
			} else {
				ran = append(ran, strings.TrimSpace(s.Run))
			}
			runs += s.Run + "\n"
		}
		if !slices.Equal(uses, w.uses) {
			t.Errorf("%s: uses %v, want %v", name, uses, w.uses)
		}
		for _, sub := range w.runs {
			if !strings.Contains(runs, sub) {
				t.Errorf("%s: no step runs %q", name, sub)
			}
		}
		if w.ordered != nil && !slices.Equal(ran, w.ordered) {
			t.Errorf("%s: run steps %v, want %v in that order", name, ran, w.ordered)
		}
		if got := strings.Contains(runs, "-race"); got != w.race {
			t.Errorf("%s: -race present = %v, want %v", name, got, w.race)
		}
		for _, bad := range []string{"git push", "gh ", "curl ", "docker "} { // a file only: nothing talks to a remote
			if strings.Contains(runs, bad) {
				t.Errorf("%s: step runs %q", name, bad)
			}
		}
	}
}

// call2 posts a reply and ignores the outcome: the server is torn down under it.
func call2(url, token string) {
	req, _ := http.NewRequest("POST", url, strings.NewReader(`{"reply":"once"}`))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	if res, err := (&http.Client{Timeout: 10 * time.Second}).Do(req); err == nil {
		res.Body.Close()
	}
}

// The server's timing defaults are pinned here: nothing else observes them. Read and
// Write timeouts stay zero because WS connections are hijacked and long-lived.
func TestNewHTTPServerDefaults(t *testing.T) {
	type key struct{}
	base := context.WithValue(context.Background(), key{}, "base")
	h := http.NewServeMux()
	srv := newHTTPServer(h, base)
	if srv.Handler != h {
		t.Error("Handler is not the one passed")
	}
	for _, c := range []struct {
		name      string
		got, want time.Duration
	}{
		{"ReadHeaderTimeout", srv.ReadHeaderTimeout, 10 * time.Second},
		{"IdleTimeout", srv.IdleTimeout, 120 * time.Second},
		{"ReadTimeout", srv.ReadTimeout, 0},
		{"WriteTimeout", srv.WriteTimeout, 0},
	} {
		if c.got != c.want {
			t.Errorf("%s = %v, want %v", c.name, c.got, c.want)
		}
	}
	if srv.BaseContext == nil || srv.BaseContext(nil) != base {
		t.Error("BaseContext does not return the base context")
	}
}

// --- single-instance lease ----------------------------------------------------

// rawDB is a second, raw handle on a Node's database: the tests read and tamper with the
// lease row the way another process (or a fault) would.
func rawDB(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	return db
}

func leaseRow(t *testing.T, db *sql.DB) (inst string, pid, hb int64) {
	t.Helper()
	var i sql.NullString
	var p, h sql.NullInt64
	if err := db.QueryRow(`SELECT instance_id, pid, heartbeat_at FROM node WHERE id=1`).Scan(&i, &p, &h); err != nil {
		t.Fatal(err)
	}
	return i.String, p.Int64, h.Int64
}

// seedDB creates a database with no lease and returns its path and node_id.
func seedDB(t *testing.T) (path, id string) {
	t.Helper()
	path = dbFile(t)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	st, err := events.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if id, err = st.NodeID(context.Background()); err != nil {
		t.Fatal(err)
	}
	return path, id
}

func fastHeartbeat(t *testing.T) {
	t.Helper()
	old := heartbeatEvery
	heartbeatEvery = 20 * time.Millisecond
	t.Cleanup(func() { heartbeatEvery = old })
}

func eventRows(t *testing.T, db *sql.DB) (n int) {
	t.Helper()
	if err := db.QueryRow(`SELECT count(*) FROM events`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestSecondNodeRefused(t *testing.T) {
	var connects atomic.Int32
	swapProvider(t, func() (provider.Provider, error) {
		return probe{fake.New(), func() { connects.Add(1) }}, nil
	})
	path := dbFile(t)
	a := start(t, map[string]string{"TSUKURU_DB_PATH": path})
	a.url()
	db := rawDB(t, path)
	inst, pid, _ := leaseRow(t, db)
	rows := eventRows(t, db)

	b := start(t, map[string]string{"TSUKURU_DB_PATH": path})
	if code := b.exit(); code != 3 {
		t.Fatalf("second Node exit %d, want 3; stderr:\n%s", code, b.out)
	}
	if !strings.Contains(b.out.String(), "retry in") {
		t.Errorf("message does not name the wait:\n%s", b.out)
	}
	if urlRe.MatchString(b.out.String()) || strings.Contains(b.out.String(), "token") {
		t.Errorf("a refused Node printed a URL or token:\n%s", b.out)
	}
	if n := connects.Load(); n != 1 {
		t.Errorf("provider Connect called %d times, want 1 (only the first Node)", n)
	}
	if i2, p2, _ := leaseRow(t, db); i2 != inst || p2 != pid {
		t.Errorf("the holder's lease changed: %q/%d -> %q/%d", inst, pid, i2, p2)
	}
	if n := eventRows(t, db); n != rows {
		t.Errorf("event rows %d -> %d after a refused start", rows, n)
	}
}

func TestRestartAfterGracefulStop(t *testing.T) {
	path := dbFile(t)
	a := start(t, map[string]string{"TSUKURU_DB_PATH": path})
	a.url()
	a.cancel()
	if code := a.exit(); code != 0 {
		t.Fatalf("first Node exit %d; stderr:\n%s", code, a.out)
	}
	if inst, _, _ := leaseRow(t, rawDB(t, path)); inst != "" {
		t.Errorf("lease left behind after a graceful stop: %q", inst)
	}
	b := start(t, map[string]string{"TSUKURU_DB_PATH": path})
	b.url() // the restart is not refused
}

func TestRestartBeforeExpiry(t *testing.T) {
	path, _ := seedDB(t)
	db := rawDB(t, path)
	if _, err := db.Exec(`UPDATE node SET instance_id='old', pid=7, started_at=1, heartbeat_at=?`, time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	n := start(t, map[string]string{"TSUKURU_DB_PATH": path})
	if code := n.exit(); code != 3 {
		t.Errorf("exit %d for a live lease, want 3; stderr:\n%s", code, n.out)
	}
}

func TestStaleLeaseTakeover(t *testing.T) {
	path, id := seedDB(t)
	db := rawDB(t, path)
	if _, err := db.Exec(`UPDATE node SET instance_id='old', pid=7, started_at=1, heartbeat_at=1`); err != nil {
		t.Fatal(err)
	}
	n := start(t, map[string]string{"TSUKURU_DB_PATH": path})
	n.url()
	if inst, _, _ := leaseRow(t, db); inst == "old" || inst == "" {
		t.Errorf("stale lease not taken over: %q", inst)
	}
	var got string
	if err := db.QueryRow(`SELECT node_id FROM node`).Scan(&got); err != nil || got != id {
		t.Errorf("node_id %q (err %v), want the unchanged %q", got, err, id)
	}
}

func TestHeartbeatDuringSlowStartup(t *testing.T) {
	fastHeartbeat(t)
	path := dbFile(t)
	var advanced atomic.Bool
	swapProvider(t, func() (provider.Provider, error) {
		return probe{fake.New(), func() {
			db := rawDB(t, path)
			_, _, first := leaseRow(t, db)
			for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
				if _, _, hb := leaseRow(t, db); hb > first {
					advanced.Store(true)
					return
				}
			}
		}}, nil
	})
	n := start(t, map[string]string{"TSUKURU_DB_PATH": path})
	n.url()
	if !advanced.Load() {
		t.Error("the lease was not heartbeated while the provider was still connecting")
	}
}

func TestLeaseLostExits1(t *testing.T) {
	fastHeartbeat(t)
	path := dbFile(t)
	n := start(t, map[string]string{"TSUKURU_DB_PATH": path})
	n.url()
	if _, err := rawDB(t, path).Exec(`UPDATE node SET instance_id='thief'`); err != nil {
		t.Fatal(err)
	}
	if code := n.exit(); code != 1 {
		t.Errorf("exit %d after the lease was lost, want 1; stderr:\n%s", code, n.out)
	}
	if !strings.Contains(n.out.String(), "lease lost") {
		t.Errorf("no 'lease lost' line:\n%s", n.out)
	}
}

// A beat slower than the interval must still be followed by a full idle interval: a
// ticker would fire again at once, and back-to-back writes on a slow disk starve every
// other connection's busy handler (SQLITE_BUSY after busy_timeout).
func TestKeepLeaseIdlesAfterSlowBeat(t *testing.T) {
	const every = 20 * time.Millisecond
	var mu sync.Mutex
	var starts, ends []time.Time
	ctx, cancel := context.WithCancel(context.Background())
	done := keepLease(ctx, func(context.Context) error {
		mu.Lock()
		starts = append(starts, time.Now())
		n := len(starts)
		mu.Unlock()
		time.Sleep(3 * every)
		mu.Lock()
		ends = append(ends, time.Now())
		mu.Unlock()
		if n == 4 {
			cancel()
		}
		return nil
	}, every, make(chan error, 1), cancel)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("keepLease did not stop")
	}
	for i := 1; i < len(starts); i++ {
		if gap := starts[i].Sub(ends[i-1]); gap < every {
			t.Errorf("beat %d began %v after beat %d ended, want at least %v", i+1, gap, i, every)
		}
	}
}

func TestHeartbeatWriteFailureStops(t *testing.T) {
	fastHeartbeat(t)
	path := dbFile(t)
	n := start(t, map[string]string{"TSUKURU_DB_PATH": path})
	n.url()
	if _, err := rawDB(t, path).Exec(`DROP TABLE node`); err != nil {
		t.Fatal(err)
	}
	if code := n.exit(); code == 0 {
		t.Errorf("exit 0 although the heartbeat cannot be written; stderr:\n%s", n.out)
	}
}

// blockedConnect holds Connect until the run is cancelled, like an OpenCode that never answers.
type blockedConnect struct {
	*fake.Fake
	entered chan struct{}
}

func (b blockedConnect) Connect(ctx context.Context) (<-chan provider.Event, error) {
	close(b.entered)
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestLeaseLostDuringStartupExits1(t *testing.T) {
	fastHeartbeat(t)
	path := dbFile(t)
	entered := make(chan struct{})
	swapProvider(t, func() (provider.Provider, error) { return blockedConnect{fake.New(), entered}, nil })
	n := start(t, map[string]string{"TSUKURU_DB_PATH": path})
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("Connect not reached")
	}
	if _, err := rawDB(t, path).Exec(`UPDATE node SET instance_id='thief'`); err != nil {
		t.Fatal(err)
	}
	if code := n.exit(); code != 1 {
		t.Errorf("exit %d, want 1; stderr:\n%s", code, n.out)
	}
	if !strings.Contains(n.out.String(), "lease lost") {
		t.Errorf("startup aborted without naming the lost lease:\n%s", n.out)
	}
}

// nodeInfo reads GET /node from a running Node.
func nodeInfo(t *testing.T, n *node) map[string]any {
	t.Helper()
	base, tok, _ := strings.Cut(n.url(), "/#token=")
	code, body := call(t, "GET", base+"/api/v1/node", tok, "")
	var m map[string]any
	if code != 200 || json.Unmarshal([]byte(body), &m) != nil {
		t.Fatalf("GET /node: %d %q", code, body)
	}
	return m
}

func TestVersionDefaultsDev(t *testing.T) {
	if m := nodeInfo(t, start(t, nil)); m["version"] != "dev" || m["node_id"] == "" || len(m) != 4 {
		t.Errorf("node info = %v", m)
	}
}

func TestVersionInjected(t *testing.T) {
	old := version
	t.Cleanup(func() { version = old })
	version = "1.2.3"
	if m := nodeInfo(t, start(t, nil)); m["version"] != "1.2.3" {
		t.Errorf("version = %v, want 1.2.3", m["version"])
	}
}

// the id served is the persisted one, and it survives a restart
func TestNodeIDServedIsPersisted(t *testing.T) {
	db := dbFile(t)
	a := start(t, map[string]string{"TSUKURU_DB_PATH": db})
	first := nodeInfo(t, a)["node_id"]
	a.cancel()
	a.exit()
	if again := nodeInfo(t, start(t, map[string]string{"TSUKURU_DB_PATH": db}))["node_id"]; first == "" || again != first {
		t.Errorf("node_id %q after restart, want %q", again, first)
	}
}

// TestRunInvalidPublicURLExits2: a bad TSUKURU_PUBLIC_URL refuses startup naming the
// variable and the value (the format rules live in config's table); nothing is created,
// bound or printed, so no pairing code exists to leak.
func TestRunInvalidPublicURLExits2(t *testing.T) {
	for _, bad := range []string{"http://x.ts.net", "https://x.ts.net/", "https://x.ts.net:443"} {
		t.Run(bad, func(t *testing.T) {
			addr := freeAddr(t)
			n := configRefused(t, map[string]string{"TSUKURU_PUBLIC_URL": bad, "TSUKURU_ADDR": addr})
			out := n.out.String()
			if !strings.Contains(out, "TSUKURU_PUBLIC_URL") || !strings.Contains(out, bad) {
				t.Errorf("the refusal does not name the variable and the value %q:\n%s", bad, out)
			}
			if strings.Contains(out, "pair ") || strings.Contains(out, "#code=") {
				t.Errorf("a pair line was printed on the refusal path:\n%s", out)
			}
			if !refused(addr) {
				t.Errorf("something listens on %s after the refusal", addr)
			}
		})
	}
}

// TestRunPublicURL: with a public URL the loopback open line stays, the public open line
// follows, and the single pair line (last) carries the only copy of the code under the
// public base. Through the real listener, the public Host and Origin pass the edge.
func TestRunPublicURL(t *testing.T) {
	for _, tc := range []struct{ public, host string }{
		{"https://box.ts.net", "box.ts.net"},
		{"https://box.ts.net:8443", "box.ts.net:8443"},
	} {
		t.Run(tc.public, func(t *testing.T) {
			n := start(t, map[string]string{"TSUKURU_PUBLIC_URL": tc.public, "TSUKURU_WEB_DIR": webFixture(t)})
			base, code := n.pair()
			if base != tc.public {
				t.Fatalf("pair base %q, want %q", base, tc.public)
			}
			out := n.out.String()
			loop := n.open()
			lines := []string{"tsukuru: open " + loop + "\n", "tsukuru: open " + tc.public + "/\n", "tsukuru: pair " + tc.public + "/#code=" + code}
			at := -1
			for _, l := range lines {
				i := strings.Index(out, l)
				if i <= at {
					t.Fatalf("line %q missing or out of order (open, public open, pair); stderr:\n%s", l, out)
				}
				at = i
			}
			if strings.Contains(out, "pair http://") || strings.Count(out, code) != 1 {
				t.Errorf("want one pair line and the code exactly once; stderr:\n%s", out)
			}
			loopBase := strings.TrimSuffix(loop, "/")
			req, _ := http.NewRequest("GET", loopBase+"/", nil)
			req.Host = tc.host
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			res.Body.Close()
			if want := " wss://" + tc.host + ";"; res.StatusCode != 200 || !strings.Contains(res.Header.Get("Content-Security-Policy"), want) {
				t.Errorf("GET / with Host %s: %d, CSP %q, want 200 and %q", tc.host, res.StatusCode, res.Header.Get("Content-Security-Policy"), want)
			}
			ex, _ := http.NewRequest("POST", loopBase+"/api/v1/auth/exchange", strings.NewReader(fmt.Sprintf(`{"code":%q,"name":"t"}`, code)))
			ex.Host, ex.Header = tc.host, http.Header{"Origin": {tc.public}, "Content-Type": {"application/json"}}
			res, err = http.DefaultClient.Do(ex)
			if err != nil {
				t.Fatal(err)
			}
			res.Body.Close()
			if res.StatusCode != 201 {
				t.Errorf("exchange with the public Host and Origin: %d, want 201", res.StatusCode)
			}
		})
	}
}

// TestRunUnknownProviderExit2BeforeStore: a typo in TSUKURU_PROVIDER used to run OpenCode
// silently. It is now a configuration refusal: exit 2 naming the allowed values, before the
// store opens, with no token or pairing line.
func TestRunUnknownProviderExit2BeforeStore(t *testing.T) {
	for _, name := range []string{"claud", "Fake", "OPENCODE", "Claude", "nope", " fake"} {
		t.Run(name, func(t *testing.T) {
			db := dbFile(t)
			addr := freeAddr(t)
			n := start(t, map[string]string{"TSUKURU_PROVIDER": name, "TSUKURU_DB_PATH": db, "TSUKURU_ADDR": addr})
			if code := n.exit(); code != 2 {
				t.Fatalf("exit %d, want 2; stderr:\n%s", code, n.out)
			}
			out := n.out.String()
			for _, want := range []string{"TSUKURU_PROVIDER", "opencode", "fake", "claude"} {
				if !strings.Contains(out, want) {
					t.Errorf("the refusal does not mention %q:\n%s", want, out)
				}
			}
			for _, bad := range []string{"tsukuru: open", "tsukuru: pair", "#code=", "token=", fixedToken} {
				if strings.Contains(out, bad) {
					t.Errorf("output contains %q:\n%s", bad, out)
				}
			}
			if _, err := os.Stat(filepath.Dir(db)); err == nil {
				t.Error("the DB dir exists: the store opened before the provider was refused")
			}
			if !refused(addr) {
				t.Error("something listens on the chosen port")
			}
		})
	}
}

// TestRunKnownProvidersAccepted: unset, "opencode" and "fake" still get through step 1.
func TestRunKnownProvidersAccepted(t *testing.T) {
	for _, name := range []string{"", "opencode", "fake"} {
		t.Run("["+name+"]", func(t *testing.T) {
			var built bool
			swapProvider(t, func() (provider.Provider, error) { built = true; return fake.New(), nil })
			n := start(t, map[string]string{"TSUKURU_PROVIDER": name})
			n.open() // reached the listener
			if !built {
				t.Error("the provider was never built")
			}
			n.cancel()
			if code := n.exit(); code != 0 {
				t.Errorf("exit %d, want 0; stderr:\n%s", code, n.out)
			}
		})
	}
}

// TestRunNodeReportsTheProviderName: /node carries the name of the provider that ran.
func TestRunNodeReportsTheProviderName(t *testing.T) {
	m := nodeInfo(t, start(t, nil))
	p, _ := m["provider"].(map[string]any)
	caps, _ := p["capabilities"].(map[string]any)
	if p["name"] != "fake" || len(caps) != 6 || caps["usage"] != true || caps["permissions_durable"] != true {
		t.Errorf("provider = %v", m["provider"])
	}
}

// providerStates reads GET /providers from a running Node as name -> "status/reason".
func providerStates(t *testing.T, n *node) map[string]string {
	t.Helper()
	base := strings.TrimSuffix(n.open(), "/")
	code, body := call(t, "GET", base+"/api/v1/providers", n.tok, "")
	var r struct {
		Providers []struct{ Name, Status, Reason string }
	}
	if code != 200 || json.Unmarshal([]byte(body), &r) != nil {
		t.Fatalf("GET /providers: %d %q", code, body)
	}
	out := map[string]string{}
	for _, p := range r.Providers {
		out[p.Name] = p.Status + "/" + p.Reason
	}
	return out
}

// TestRunStartsWithNoProvider: with TSUKURU_PROVIDER unset and neither provider there, the
// Node still binds and serves, reports both unavailable, and exits only when cancelled.
func TestRunStartsWithNoProvider(t *testing.T) {
	ocAddr := freeAddr(t)
	n := start(t, map[string]string{
		"TSUKURU_PROVIDER": "", "TSUKURU_CLAUDE_BIN": filepath.Join(t.TempDir(), "no-claude.exe"),
		"CLAUDE_CONFIG_DIR": t.TempDir(), "TSUKURU_OPENCODE_URL": "http://" + ocAddr,
	})
	n.open()
	got := providerStates(t, n)
	if len(got) != 2 || !strings.HasPrefix(got["claude"], "unavailable/") || got["opencode"] != "unavailable/not reachable" {
		t.Errorf("providers = %v, want claude and opencode both unavailable", got)
	}
	select {
	case <-n.done:
		t.Fatalf("run returned %d before it was cancelled; stderr:\n%s", n.code, n.out)
	default:
	}
	out := n.out.String()
	if strings.Count(out, `msg="provider unavailable"`) != 2 || strings.Contains(out, ocAddr) {
		t.Errorf("want one fixed line per unavailable provider and no address:\n%s", out)
	}
	n.cancel()
	if code := n.exit(); code != 0 {
		t.Errorf("exit %d after cancel, want 0; stderr:\n%s", code, n.out)
	}
}

// unreachable is a member whose Connect always fails, the way a provider that is not
// running does.
type unreachable struct{ *fake.Fake }

func (unreachable) Connect(context.Context) (<-chan provider.Event, error) {
	return nil, errors.New("connection refused")
}

// TestNodeProviderIsFirstAvailable: /node names the first member that came up at startup,
// not the first one configured, and /providers lists both in their configured order.
func TestNodeProviderIsFirstAvailable(t *testing.T) {
	swapMembers(t, func() ([]provider.Member, error) {
		return []provider.Member{{Name: "a", P: unreachable{fake.New()}}, {Name: "b", P: fake.New()}}, nil
	})
	n := start(t, nil)
	p, _ := nodeInfo(t, n)["provider"].(map[string]any)
	if p["name"] != "b" {
		t.Errorf("/node provider = %v, want b", p["name"])
	}
	if got := providerStates(t, n); len(got) != 2 || got["a"] != "unavailable/not reachable" || got["b"] != "available/" {
		t.Errorf("providers = %v", got)
	}
}

// TestLateMemberIsRecovered: a provider that is down at startup and comes up on a later
// retry gets its stranded command recovered then, without a restart.
func TestLateMemberIsRecovered(t *testing.T) {
	old := routerRetry
	routerRetry = 50 * time.Millisecond
	t.Cleanup(func() { routerRetry = old })
	stub := ocstub.New("s3cret")
	defer stub.Close()
	stub.SetHealthy(false)
	db := filepath.Join(t.TempDir(), "tsukuru.db")
	strandedFor(t, db, "opencode", "s1", "p1", "cmd-1")
	n := start(t, map[string]string{
		"TSUKURU_PROVIDER": "opencode", "TSUKURU_OPENCODE_URL": stub.URL(), "TSUKURU_OPENCODE_PASSWORD": "s3cret",
		"TSUKURU_DB_PATH": db,
	})
	if got := providerStates(t, n); got["opencode"] != "unavailable/not reachable" {
		t.Fatalf("providers = %v, want opencode unavailable at startup", got)
	}
	base := strings.TrimSuffix(n.open(), "/")
	lines := func() []string {
		code, body := call(t, "GET", base+"/api/v1/events?from_seq=0", n.tok, "")
		if code != 200 {
			t.Fatalf("GET /events: %d %q", code, body)
		}
		return eventLines(t, body)
	}
	if got := lines(); len(got) != 4 {
		t.Fatalf("recovered while the provider was down: %v", got)
	}
	stub.SetHealthy(true)
	want := []string{
		"provider.permission.asked",
		"cmd-1 command.transitioned:REQUESTED",
		"cmd-1 command.transitioned:ACCEPTED",
		"cmd-1 command.transitioned:DISPATCHED",
		"cmd-1 command.transitioned:ACKNOWLEDGED",
		"cmd-1 command.transitioned:EXECUTING",
		"cmd-1 command.transitioned:SUCCEEDED",
	}
	n.eventually(func() bool { return slices.Equal(lines(), want) })
	if got := providerStates(t, n); got["opencode"] != "available/" {
		t.Errorf("providers = %v, want opencode available", got)
	}
	if strings.Contains(n.out.String(), "s3cret") {
		t.Errorf("the password reached the log:\n%s", n.out)
	}
}

// TestRunRecoversUntaggedRowsOfListedSession: a command stranded before rows carried their
// provider (migration 008) is recovered at startup when a member lists its session: the
// Router claims the listing when the member connects, before recovery runs.
func TestRunRecoversUntaggedRowsOfListedSession(t *testing.T) {
	db := filepath.Join(t.TempDir(), "tsukuru.db")
	strandedFor(t, db, "", "s1", "p1", "cmd-1")
	f := fake.New()
	f.AddSession(provider.Session{ID: "s1"})
	swapProvider(t, func() (provider.Provider, error) { return f, nil })
	n := start(t, map[string]string{"TSUKURU_DB_PATH": db})
	base := strings.TrimSuffix(n.open(), "/")
	code, body := call(t, "GET", base+"/api/v1/events?from_seq=0", n.tok, "")
	if code != 200 {
		t.Fatalf("GET /events: %d %q", code, body)
	}
	want := []string{
		"provider.permission.asked",
		"cmd-1 command.transitioned:REQUESTED",
		"cmd-1 command.transitioned:ACCEPTED",
		"cmd-1 command.transitioned:DISPATCHED",
		"cmd-1 command.transitioned:ACKNOWLEDGED",
		"cmd-1 command.transitioned:EXECUTING",
		"cmd-1 command.transitioned:SUCCEEDED",
	}
	if got := eventLines(t, body); !slices.Equal(got, want) {
		t.Fatalf("the untagged command was not recovered at startup:\n got %v\nwant %v", got, want)
	}
}
