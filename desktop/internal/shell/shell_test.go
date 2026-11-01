package shell

import (
	"bytes"
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"log"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"tsukuru/desktop/internal/webdist"
	"tsukuru/node/nodeapp"
)

const secretCode = "ZXCV5678"

type fakeWindow struct {
	mu    sync.Mutex
	calls []string
	// onCall runs before every call is recorded; tests use it to prove the
	// shell holds no lock of its own while it drives the window (D9).
	onCall func()
	// What Visible, Focused and Minimised report.
	visible, focused, minimised bool
}

func (w *fakeWindow) rec(s string) {
	if w.onCall != nil {
		w.onCall()
	}
	w.mu.Lock()
	w.calls = append(w.calls, s)
	w.mu.Unlock()
}
func (w *fakeWindow) Hide()             { w.rec("hide") }
func (w *fakeWindow) Visible() bool     { return w.visible }
func (w *fakeWindow) Focused() bool     { return w.focused }
func (w *fakeWindow) Minimised() bool   { return w.minimised }
func (w *fakeWindow) SetURL(u string)   { w.rec("url:" + u) }
func (w *fakeWindow) Show()             { w.rec("show") }
func (w *fakeWindow) Focus()            { w.rec("focus") }
func (w *fakeWindow) Restore()          { w.rec("restore") }
func (w *fakeWindow) SetTitle(t string) { w.rec("title:" + t) }
func (w *fakeWindow) log() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.calls...)
}

// fakeShell wires fakes: a Probe that passes and a Run that records its options
// and fires OnReady once with the secret code.
func fakeShell(opts *nodeapp.Options, exit int) *Shell {
	s := New()
	s.Probe = func(string) error { return nil }
	s.Run = func(_ context.Context, o nodeapp.Options) int {
		*opts = o
		if o.OnReady != nil {
			o.OnReady("http://127.0.0.1:7878", secretCode)
		}
		return exit
	}
	return s
}

// DS-1.S1: the navigation URL is the loopback base, a slash and #code=<code>.
func TestBuildURLsBaseThenFragment(t *testing.T) {
	got := BuildURL("http://127.0.0.1:7878", "ABCD1234")
	if want := "http://127.0.0.1:7878/#code=ABCD1234"; got != want {
		t.Errorf("BuildURL = %q, want %q", got, want)
	}
	if got := BuildURL("http://127.0.0.1:7878/", "ABCD1234"); got != "http://127.0.0.1:7878/#code=ABCD1234" {
		t.Errorf("trailing slash not normalised: %q", got)
	}
}

// D6: one navigation with the built URL (from the ready arguments only), then Show.
func TestReadyNavigatesOnceWithBuiltURLThenShow(t *testing.T) {
	var o nodeapp.Options
	s := fakeShell(&o, 0)
	w := &fakeWindow{}
	if _, err := s.Start(context.Background(), w); err != nil {
		t.Fatal(err)
	}
	want := []string{"url:http://127.0.0.1:7878/#code=" + secretCode, "show"}
	got := w.log()
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("window calls = %q, want %q", got, want)
	}
}

// DS-1.S2: quiet, embedded client, no stdin loop, a sink that never holds the code.
func TestRunOptionsQuietEmbeddedFSAndSink(t *testing.T) {
	var o nodeapp.Options
	s := fakeShell(&o, 0)
	s.Version = "9.9.9"
	if _, err := s.Start(context.Background(), &fakeWindow{}); err != nil {
		t.Fatal(err)
	}
	if !o.Quiet {
		t.Error("Quiet must be true")
	}
	if o.Stdin != nil {
		t.Error("Stdin must be nil (no pair loop)")
	}
	if o.Stderr == nil {
		t.Fatal("Stderr must be a non-nil sink")
	}
	if o.Version != "9.9.9" {
		t.Errorf("Version = %q", o.Version)
	}
	if o.Web == nil {
		t.Fatal("Web must be the embedded client")
	}
	want, err := fs.ReadFile(webdist.FS(), "index.html")
	if err != nil {
		t.Fatal(err)
	}
	got, err := fs.ReadFile(o.Web, "index.html")
	if err != nil || !bytes.Equal(got, want) {
		t.Errorf("Web is not the embedded dist (err=%v)", err)
	}
}

// D5: the address is fixed; no fallback port.
func TestShellEnvSetsFixedAddr(t *testing.T) {
	t.Setenv("TSUKURU_ADDR", "127.0.0.1:0")
	var probed, env string
	s := New()
	s.Probe = func(addr string) error { probed = addr; return nil }
	s.Run = func(context.Context, nodeapp.Options) int {
		env = os.Getenv("TSUKURU_ADDR")
		return 0
	}
	if _, err := s.Start(context.Background(), &fakeWindow{}); err != nil {
		t.Fatal(err)
	}
	if Addr != "127.0.0.1:7878" || probed != Addr || env != Addr {
		t.Errorf("addr=%q probed=%q env=%q, want all 127.0.0.1:7878", Addr, probed, env)
	}
}

// D10: the port is probed before Run; a busy port never starts the Node.
func TestBusyPortNeverStartsRun(t *testing.T) {
	ran := false
	s := New()
	s.Probe = func(string) error { return ErrPortBusy }
	s.Run = func(context.Context, nodeapp.Options) int { ran = true; return 0 }
	_, err := s.Start(context.Background(), &fakeWindow{})
	if !errors.Is(err, ErrPortBusy) || ran {
		t.Errorf("err=%v ran=%v", err, ran)
	}
}

func TestStartReturnsRunExitCode(t *testing.T) {
	var o nodeapp.Options
	for _, code := range []int{0, 1, 2, 3} {
		exit, err := fakeShell(&o, code).Start(context.Background(), &fakeWindow{})
		if err != nil || exit != code {
			t.Errorf("exit=%d err=%v, want %d", exit, err, code)
		}
	}
}

// A6: the probe tells "port busy" apart from other failures.
func TestProbeAddrBusyFreeAndOther(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	if err := ProbeAddr(addr); !errors.Is(err, ErrPortBusy) {
		t.Errorf("busy port: err=%v, want ErrPortBusy", err)
	}
	ln.Close()
	if err := ProbeAddr(addr); err != nil {
		t.Errorf("free port: err=%v", err)
	}
	if err := ProbeAddr("256.256.256.256:1"); err == nil || errors.Is(err, ErrPortBusy) {
		t.Errorf("invalid address: err=%v, want a non-busy error", err)
	}
}

// DS-2.S1: across probe + Run + ready the code reaches the window and nowhere else.
func TestFullHeadlessStartupLeaksNoCode(t *testing.T) {
	var logs bytes.Buffer
	log.SetOutput(&logs)
	defer log.SetOutput(os.Stderr)
	var o nodeapp.Options
	s := fakeShell(&o, 1)
	w := &fakeWindow{}
	_, err := s.Start(context.Background(), w)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(logs.String(), secretCode) {
		t.Errorf("log carries the code: %q", logs.String())
	}
	if sink, ok := o.Stderr.(*bytes.Buffer); ok && strings.Contains(sink.String(), secretCode) {
		t.Errorf("sink carries the code")
	}
	if _, werr := io.WriteString(o.Stderr, "x"); werr != nil {
		t.Errorf("sink must be writable: %v", werr)
	}
	for _, c := range w.log() {
		if strings.Contains(c, secretCode) && !strings.HasPrefix(c, "url:") {
			t.Errorf("code in a non-URL window call: %q", c)
		}
	}
}

// DS-2.S4: no desktop non-test source prints, logs or formats the ready arguments.
func TestNoPrintOfReadyArguments(t *testing.T) {
	root := filepath.Join("..", "..")
	var files []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == "dist" || d.Name() == "stub") {
			return filepath.SkipDir
		}
		if !d.IsDir() && strings.HasSuffix(p, ".go") && !strings.HasSuffix(p, "_test.go") {
			files = append(files, p)
		}
		return nil
	})
	if err != nil || len(files) == 0 {
		t.Fatalf("walk: %v (%d files)", err, len(files))
	}
	banned := map[string]bool{"code": true, "base": true, "url": true, "u": true}
	for _, f := range files {
		fset := token.NewFileSet()
		af, err := parser.ParseFile(fset, f, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(af, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || !isOutputCall(call) {
				return true
			}
			for _, a := range call.Args {
				ast.Inspect(a, func(m ast.Node) bool {
					if id, ok := m.(*ast.Ident); ok && banned[id.Name] {
						t.Errorf("%s: output call takes %q", fset.Position(call.Pos()), id.Name)
					}
					return true
				})
			}
			return true
		})
	}
}

func isOutputCall(c *ast.CallExpr) bool {
	switch f := c.Fun.(type) {
	case *ast.Ident:
		return f.Name == "print" || f.Name == "println" || f.Name == "panic"
	case *ast.SelectorExpr:
		if p, ok := f.X.(*ast.Ident); ok {
			return p.Name == "fmt" || p.Name == "log" || p.Name == "slog" || p.Name == "errors"
		}
	}
	return false
}

// D10/layering: the shell core never imports Wails.
func TestShellPackageImportsNoWails(t *testing.T) {
	files, _ := filepath.Glob("*.go")
	for _, f := range files {
		af, err := parser.ParseFile(token.NewFileSet(), f, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, im := range af.Imports {
			if p, _ := strconv.Unquote(im.Path.Value); strings.Contains(p, "wailsapp") {
				t.Errorf("%s imports %s", f, p)
			}
		}
	}
}
