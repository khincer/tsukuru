package nodeapp

import (
	"context"
	"io"
	"io/fs"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"
)

// codeRe is the 8-char pairing code alphabet.
var codeRe = regexp.MustCompile(`^[A-HJKMNP-TV-Z2-9]{8}$`)

// readyRec records every OnReady call.
type readyRec struct {
	mu    sync.Mutex
	calls [][2]string
}

func (r *readyRec) fn(base, code string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, [2]string{base, code})
}

func (r *readyRec) all() [][2]string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([][2]string(nil), r.calls...)
}

// begin is start with the Options in the test's hands: the same environment, a Run on its
// own goroutine, the same cancel-and-wait cleanup.
func begin(t *testing.T, env map[string]string, mod func(*Options)) *node {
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
	ctx, cancel := context.WithCancel(context.Background())
	n := &node{t: t, out: &syncBuf{}, tok: all["TSUKURU_TOKEN"], cancel: cancel, done: make(chan struct{})}
	in, inW := io.Pipe()
	n.in = inW
	o := Options{Stderr: n.out, Stdin: in}
	if mod != nil {
		mod(&o)
	}
	go func() { n.code = Run(ctx, o); close(n.done) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-n.done:
		case <-time.After(10 * time.Second):
		}
		inW.Close()
		in.Close()
	})
	return n
}

func TestOnReadyCalledOnceWithLoopbackBaseAndCode(t *testing.T) {
	var rec readyRec
	n := begin(t, nil, func(o *Options) { o.OnReady = rec.fn })
	open := n.open()
	n.eventually(func() bool { return len(rec.all()) > 0 })
	got := rec.all()
	if len(got) != 1 {
		t.Fatalf("OnReady called %d times, want 1", len(got))
	}
	if want := strings.TrimSuffix(open, "/"); got[0][0] != want {
		t.Errorf("base %q, want the bound listener %q", got[0][0], want)
	}
	if !codeRe.MatchString(got[0][1]) {
		t.Errorf("code %q is not an 8-char pairing code", got[0][1])
	}
	if st, body, _ := exchange(t, got[0][0], got[0][1]); st != 201 {
		t.Errorf("the ready code does not pair: %d %q", st, body)
	}
	time.Sleep(100 * time.Millisecond)
	if n := len(rec.all()); n != 1 {
		t.Errorf("OnReady called %d times in total, want 1", n)
	}
}

func TestOnReadyFiresAfterServing(t *testing.T) {
	status := make(chan int, 1)
	var tok = fixedToken
	n := begin(t, nil, func(o *Options) {
		o.OnReady = func(base, _ string) {
			req, _ := http.NewRequest("GET", base+"/api/v1/node", nil)
			req.Header.Set("Authorization", "Bearer "+tok)
			res, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
			if err != nil {
				status <- -1
				return
			}
			res.Body.Close()
			status <- res.StatusCode
		}
	})
	select {
	case st := <-status:
		if st != 200 {
			t.Fatalf("GET /api/v1/node from inside OnReady: %d, want 200", st)
		}
	case <-time.After(15 * time.Second):
		t.Fatalf("OnReady never fired; stderr:\n%s", n.out)
	}
}

func TestNilOnReadyDoesNotPanic(t *testing.T) {
	n := begin(t, nil, func(o *Options) { o.OnReady = nil })
	n.open()
	n.cancel()
	if code := n.exit(); code != 0 {
		t.Errorf("exit %d, want 0; stderr:\n%s", code, n.out)
	}
}

func TestOnReadyBaseIsLoopbackEvenWithPublicURL(t *testing.T) {
	var rec readyRec
	n := begin(t, map[string]string{"TSUKURU_PUBLIC_URL": "https://tsukuru.example.com"},
		func(o *Options) { o.OnReady = rec.fn })
	n.open()
	n.eventually(func() bool { return len(rec.all()) > 0 })
	if base := rec.all()[0][0]; !strings.HasPrefix(base, "http://127.0.0.1:") {
		t.Errorf("base %q, want the loopback base", base)
	}
}

func TestOnReadyNotCalledOnRefusedExit(t *testing.T) {
	t.Run("config refused is exit 2", func(t *testing.T) {
		var rec readyRec
		n := begin(t, map[string]string{"TSUKURU_ADDR": "0.0.0.0:0"}, func(o *Options) { o.OnReady = rec.fn })
		if code := n.exit(); code != 2 || len(rec.all()) != 0 {
			t.Errorf("exit %d, ready calls %d; want 2 and 0", code, len(rec.all()))
		}
	})
	t.Run("lease held is exit 3 and mints nothing", func(t *testing.T) {
		path := dbFile(t)
		a := begin(t, map[string]string{"TSUKURU_DB_PATH": path}, nil)
		a.open()
		var rec readyRec
		b := begin(t, map[string]string{"TSUKURU_DB_PATH": path}, func(o *Options) { o.OnReady = rec.fn })
		if code := b.exit(); code != 3 {
			t.Fatalf("exit %d, want 3; stderr:\n%s", code, b.out)
		}
		if len(rec.all()) != 0 {
			t.Error("OnReady called on a refused Node")
		}
		if pairRe.MatchString(b.out.String()) || strings.Contains(b.out.String(), "#code=") {
			t.Errorf("a code reached the refused Node's output:\n%s", b.out)
		}
	})
	t.Run("busy port is exit 1", func(t *testing.T) {
		var rec readyRec
		n := begin(t, map[string]string{"TSUKURU_ADDR": busyAddr(t)}, func(o *Options) { o.OnReady = rec.fn })
		if code := n.exit(); code != 1 || len(rec.all()) != 0 {
			t.Errorf("exit %d, ready calls %d; want 1 and 0", code, len(rec.all()))
		}
	})
}

// busyAddr returns a loopback address with a live listener on it for the test's duration.
func busyAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return l.Addr().String()
}

func TestQuietNeverWritesCodeAtStartup(t *testing.T) {
	var rec readyRec
	n := begin(t, nil, func(o *Options) { o.Quiet = true; o.OnReady = rec.fn })
	n.open()
	n.eventually(func() bool { return len(rec.all()) > 0 })
	code := rec.all()[0][1]
	out := n.out.String()
	if strings.Contains(out, code) || strings.Contains(out, "#code=") || strings.Contains(out, "tsukuru: pair") {
		t.Errorf("quiet startup wrote the code or a pair line:\n%s", out)
	}
}

func TestQuietStdinPairRemintWritesNothing(t *testing.T) {
	var rec readyRec
	n := begin(t, nil, func(o *Options) { o.Quiet = true; o.OnReady = rec.fn })
	n.eventually(func() bool { return len(rec.all()) > 0 })
	base, c0 := rec.all()[0][0], rec.all()[0][1]
	if _, err := io.WriteString(n.in, "pair\n"); err != nil {
		t.Fatal(err)
	}
	// The old code stops working once the re-mint ran.
	n.eventually(func() bool {
		st, _, _ := exchange(t, base, c0)
		return st == 401
	})
	out := n.out.String()
	if strings.Contains(out, "#code=") || strings.Contains(out, "tsukuru: pair") || strings.Contains(out, c0) {
		t.Errorf("quiet re-mint wrote a code:\n%s", out)
	}
}

func TestNonQuietPrintsPairLineOnce(t *testing.T) {
	n := begin(t, nil, nil)
	n.pair()
	time.Sleep(100 * time.Millisecond)
	if c := len(pairRe.FindAllString(n.out.String(), -1)); c != 1 {
		t.Errorf("%d pair lines, want exactly 1:\n%s", c, n.out)
	}
}

func TestNilStdinStartsNoPairLoop(t *testing.T) {
	var rec readyRec
	n := begin(t, nil, func(o *Options) { o.Stdin = nil; o.OnReady = rec.fn })
	n.pair()
	n.cancel()
	if code := n.exit(); code != 0 {
		t.Errorf("exit %d with nil Stdin, want 0; stderr:\n%s", code, n.out)
	}
}

func webMap() fstest.MapFS {
	return fstest.MapFS{
		"index.html":  {Data: []byte("<!doctype html><title>embedded</title><div id=root></div>")},
		"assets/x.js": {Data: []byte("export const x = 1")},
	}
}

func TestWebFSServedViaStaticHandlerWithSecurityHeaders(t *testing.T) {
	n := begin(t, nil, func(o *Options) { o.Web = webMap() })
	base := strings.TrimSuffix(n.open(), "/")
	p := boundPort(t, base)
	code, h, body := callRes(t, "GET", base+"/", "", "")
	if code != 200 || !strings.Contains(body, "embedded") {
		t.Fatalf("GET /: %d %q, want 200 with the embedded index", code, body)
	}
	want := "default-src 'self'; connect-src 'self' ws://127.0.0.1:" + p + " ws://localhost:" + p + " ws://[::1]:" + p +
		"; object-src 'none'; base-uri 'none'; frame-ancestors 'none'"
	if got := h.Get("Content-Security-Policy"); got != want {
		t.Errorf("CSP:\n got %q\nwant %q", got, want)
	}
	code, h, _ = callRes(t, "GET", base+"/assets/x.js", "", "")
	if code != 200 || h.Get("Content-Type") != "text/javascript; charset=utf-8" {
		t.Errorf("GET /assets/x.js: %d %q", code, h.Get("Content-Type"))
	}
}

// webFSRefused runs a Node whose Web FS must be refused: exit 2, nothing bound, no DB.
func webFSRefused(t *testing.T, web fs.FS) {
	t.Helper()
	addr, db := freeAddr(t), filepath.Join(t.TempDir(), "sub", "tsukuru.db")
	n := begin(t, map[string]string{"TSUKURU_ADDR": addr, "TSUKURU_DB_PATH": db}, func(o *Options) { o.Web = web })
	if code := n.exit(); code != 2 {
		t.Fatalf("exit %d, want 2; stderr:\n%s", code, n.out)
	}
	if !refused(addr) {
		t.Error("something listens after the refusal")
	}
	if _, err := os.Stat(filepath.Dir(db)); err == nil {
		t.Error("the DB dir was created before the FS was refused")
	}
}

func TestWebFSWithoutIndexExit2NothingBinds(t *testing.T) {
	t.Run("no index.html", func(t *testing.T) {
		webFSRefused(t, fstest.MapFS{"assets/x.js": {Data: []byte("x")}})
	})
	t.Run("index.html is a directory", func(t *testing.T) {
		webFSRefused(t, fstest.MapFS{"index.html/inner": {Data: []byte("x")}})
	})
}

func TestNoWebFSNoDirServesNoClient(t *testing.T) {
	n := begin(t, nil, nil)
	base := strings.TrimSuffix(n.open(), "/")
	if code, body := call(t, "GET", base+"/", n.tok, ""); code != 404 || !strings.Contains(body, "no such route") {
		t.Errorf("GET /: %d %q, want the 404 envelope", code, body)
	}
}

func TestWebFSPrecedenceOverWebDirEnv(t *testing.T) {
	n := begin(t, map[string]string{"TSUKURU_WEB_DIR": webFixture(t)}, func(o *Options) { o.Web = webMap() })
	base := strings.TrimSuffix(n.open(), "/")
	_, _, body := callRes(t, "GET", base+"/", "", "")
	if !strings.Contains(body, "embedded") {
		t.Errorf("served %q, want the embedded FS over TSUKURU_WEB_DIR", body)
	}
	if strings.Contains(n.out.String(), "web: serving") {
		t.Errorf("TSUKURU_WEB_DIR was read:\n%s", n.out)
	}
}

func TestWebFSIgnoresInvalidWebDirEnv(t *testing.T) {
	n := begin(t, map[string]string{"TSUKURU_WEB_DIR": filepath.Join(t.TempDir(), "missing")},
		func(o *Options) { o.Web = webMap() })
	n.open()
	n.cancel()
	if code := n.exit(); code != 0 {
		t.Errorf("exit %d, want 0 (the env is not read when an FS is given)", code)
	}
}

func TestWebDirBehaviourUnchangedWithoutFS(t *testing.T) {
	dir := t.TempDir() // exists, no index.html
	n := begin(t, map[string]string{"TSUKURU_WEB_DIR": dir}, nil)
	if code := n.exit(); code != 2 {
		t.Errorf("exit %d for a dir without index.html, want 2", code)
	}
}

func TestVersionOptionDefaultsToDev(t *testing.T) {
	if m := nodeInfo(t, begin(t, nil, func(o *Options) { o.Version = "" })); m["version"] != "dev" {
		t.Errorf("version = %v, want dev", m["version"])
	}
	if m := nodeInfo(t, begin(t, nil, func(o *Options) { o.Version = "9.8.7" })); m["version"] != "9.8.7" {
		t.Errorf("version = %v, want 9.8.7", m["version"])
	}
}

func TestStderrRequiredNilRejected(t *testing.T) {
	t.Setenv("TSUKURU_PROVIDER", "fake")
	t.Setenv("TSUKURU_ADDR", "127.0.0.1:0")
	t.Setenv("TSUKURU_DB_PATH", filepath.Join(t.TempDir(), "sub", "tsukuru.db"))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if code := Run(ctx, Options{}); code != 2 {
		t.Errorf("Run with a nil Stderr returned %d, want 2", code)
	}
}

// NC-1.S2: serving an embedded client changes no Host or Origin rule.
func TestEmbeddedNodeRefusesWailsHostAndForeignOrigin(t *testing.T) {
	n := begin(t, nil, func(o *Options) { o.Web = webMap() })
	base := strings.TrimSuffix(n.open(), "/")
	do := func(host, origin string) int {
		req, _ := http.NewRequest("GET", base+"/api/v1/node", nil)
		req.Header.Set("Authorization", "Bearer "+n.tok)
		if host != "" {
			req.Host = host
		}
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		res, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	if st := do("", ""); st != 200 {
		t.Fatalf("control request: %d, want 200", st)
	}
	if st := do("wails.localhost", ""); st != 403 {
		t.Errorf("Host wails.localhost: %d, want 403", st)
	}
	if st := do("", "http://wails.localhost"); st != 403 {
		t.Errorf("foreign Origin: %d, want 403", st)
	}
}
