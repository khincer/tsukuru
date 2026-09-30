package main

import (
	"context"
	"encoding/json"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"go.yaml.in/yaml/v3"

	"tsukuru/node/internal/events"
	"tsukuru/node/internal/provider"
	"tsukuru/node/internal/provider/fake"
)

var urlRe = regexp.MustCompile(`tsukuru: open (\S+)`)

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

// node is one run() on its own goroutine; the test cancels its ctx the way a signal would.
type node struct {
	t      *testing.T
	out    *syncBuf
	cancel context.CancelFunc
	done   chan struct{}
	code   int
}

// start configures the process environment (fake provider, random loopback port,
// fresh DB path, no token) with overrides on top, and runs the node.
func start(t *testing.T, env map[string]string) *node {
	t.Helper()
	all := map[string]string{
		"TSUKURU_PROVIDER": "fake", "TSUKURU_ADDR": "127.0.0.1:0", "TSUKURU_TOKEN": "",
		"TSUKURU_ALLOWED_ORIGINS": "", "TSUKURU_DB_PATH": filepath.Join(t.TempDir(), "sub", "tsukuru.db"),
	}
	maps.Copy(all, env)
	for k, v := range all {
		t.Setenv(k, v)
	}
	ctx, cancel := context.WithCancel(context.Background())
	n := &node{t: t, out: &syncBuf{}, cancel: cancel, done: make(chan struct{})}
	go func() { n.code = run(ctx, n.out); close(n.done) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-n.done:
		case <-time.After(10 * time.Second):
		}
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

func eventually(t *testing.T, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("condition not met within 5s")
		}
	}
}

// url waits for the startup line and returns the URL it printed.
func (n *node) url() string {
	var m []string
	eventually(n.t, func() bool { m = urlRe.FindStringSubmatch(n.out.String()); return m != nil })
	return m[1]
}

func call(t *testing.T, method, url, token, body string) (int, string) {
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
	return res.StatusCode, string(b)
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

func swapProvider(t *testing.T, f func() (provider.Provider, error)) {
	t.Helper()
	old := newProvider
	newProvider = f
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
	base, tok, ok := strings.Cut(n.url(), "/#token=")
	if !ok {
		t.Fatalf("startup URL %q has no #token=", n.url())
	}
	api := base + "/api/v1"
	if code, _ := call(t, "GET", api+"/approvals", "", ""); code != 401 {
		t.Errorf("no token: status %d, want 401", code)
	}
	if code, _ := call(t, "GET", api+"/approvals", tok, ""); code != 200 {
		t.Errorf("token: status %d, want 200", code)
	}
	// The Service is wired: a prompt makes the fake ask, Run ingests it, the API lists it.
	if code, _ := call(t, "POST", api+"/sessions/s1/prompt", tok, `{"text":"hi"}`); code != 202 {
		t.Fatalf("prompt: status %d, want 202", code)
	}
	eventually(t, func() bool { return len(approvals(t, base, tok)) == 1 })
	if ids := approvals(t, base, tok); ids[0] != "s1" {
		t.Errorf("approval session %q, want s1", ids[0])
	}
	if c := strings.Count(n.out.String(), tok); c != 1 {
		t.Errorf("token appears %d times on stderr, want 1 (the startup URL only)", c)
	}
	n.cancel()
	if code := n.exit(); code != 0 {
		t.Errorf("exit %d after cancel, want 0; stderr:\n%s", code, n.out)
	}
	if !refused(strings.TrimPrefix(base, "http://")) {
		t.Error("still listening after exit")
	}
}

func TestRunGeneratesFreshToken(t *testing.T) {
	seen := map[string]bool{}
	for range 2 {
		_, tok, ok := strings.Cut(start(t, nil).url(), "#token=")
		if !ok || !regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`).MatchString(tok) {
			t.Fatalf("token %q: want 43 base64url chars", tok)
		}
		seen[tok] = true
	}
	if len(seen) != 2 {
		t.Error("two runs printed the same token")
	}
}

func TestRunEnvTokenNotPrinted(t *testing.T) {
	tok := strings.Repeat("aB_-", 8) // exactly 32 chars: the shortest accepted
	n := start(t, map[string]string{"TSUKURU_TOKEN": tok})
	u := n.url()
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

func TestRunOpenCodeDownFailsFast(t *testing.T) {
	addr := freeAddr(t)
	n := start(t, map[string]string{
		"TSUKURU_PROVIDER": "opencode", "TSUKURU_ADDR": addr, "TSUKURU_OPENCODE_URL": "http://" + freeAddr(t),
	})
	if code := n.exit(); code != 1 {
		t.Fatalf("exit %d, want 1; stderr:\n%s", code, n.out)
	}
	if s := n.out.String(); strings.Contains(s, "#token=") || urlRe.MatchString(s) {
		t.Errorf("a URL or token was printed:\n%s", s)
	}
	if !refused(addr) {
		t.Error("something listens on the chosen port")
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

// closedStream is a provider whose event stream ends while the node is still running.
type closedStream struct{ *fake.Fake }

func (closedStream) Connect(context.Context) (<-chan provider.Event, error) {
	ch := make(chan provider.Event)
	close(ch)
	return ch, nil
}

func TestRunServiceExitIsFatal(t *testing.T) {
	swapProvider(t, func() (provider.Provider, error) { return closedStream{fake.New()}, nil })
	n := start(t, nil)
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
	swapProvider(t, func() (provider.Provider, error) { return f, nil })
	db, err := os.MkdirTemp("", "tsukuru-shutdown")
	if err != nil {
		t.Fatal(err)
	}
	// The timeout path leaves the store open, so on Windows the dir may not be removable.
	t.Cleanup(func() { os.RemoveAll(db) })
	n := start(t, map[string]string{"TSUKURU_DB_PATH": filepath.Join(db, "t.db")})
	base, tok, _ := strings.Cut(n.url(), "/#token=")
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
	b, err := os.ReadFile(filepath.Join("..", "..", "..", ".github", "workflows", "ci.yml"))
	if err != nil {
		t.Fatal(err)
	}
	type step struct {
		Uses string `yaml:"uses"`
		Run  string `yaml:"run"`
	}
	var wf struct {
		Jobs map[string]struct {
			RunsOn   string `yaml:"runs-on"`
			Defaults struct {
				Run struct {
					Dir string `yaml:"working-directory"`
				}
			}
			Steps []step `yaml:"steps"`
		}
	}
	if err := yaml.Unmarshal(b, &wf); err != nil {
		t.Fatal(err)
	}
	if len(wf.Jobs) != 2 {
		t.Fatalf("%d jobs, want exactly go-ubuntu and go-windows (no web job)", len(wf.Jobs))
	}
	for name, want := range map[string]struct {
		runsOn string
		race   bool
		runs   []string
	}{
		"go-ubuntu":  {"ubuntu-latest", true, []string{"go vet", "gofmt -l", "go mod tidy -diff", "go test"}}, // -race needs cgo: Linux only
		"go-windows": {"windows-latest", false, []string{"go vet", "go test"}},
	} {
		job, ok := wf.Jobs[name]
		if !ok {
			t.Errorf("job %s missing", name)
			continue
		}
		if job.RunsOn != want.runsOn || job.Defaults.Run.Dir != "node" {
			t.Errorf("%s: runs-on %q in %q, want %q in node", name, job.RunsOn, job.Defaults.Run.Dir, want.runsOn)
		}
		var runs string
		for _, s := range job.Steps {
			runs += s.Run + "\n"
			if s.Uses != "" && !strings.HasPrefix(s.Uses, "actions/checkout@") && !strings.HasPrefix(s.Uses, "actions/setup-go@") {
				t.Errorf("%s: unexpected action %q", name, s.Uses)
			}
		}
		for _, sub := range want.runs {
			if !strings.Contains(runs, sub) {
				t.Errorf("%s: no step runs %q", name, sub)
			}
		}
		if got := strings.Contains(runs, "-race"); got != want.race {
			t.Errorf("%s: -race present = %v, want %v", name, got, want.race)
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
