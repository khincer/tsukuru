package shell

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"

	"tsukuru/node/nodeapp"
)

// The closed set of dialog texts (design #1312). Nothing else may ever be shown.
const (
	wantPort     = "Port 7878 is in use. Another Tsukuru may be running; close it and start Tsukuru again."
	wantLease    = "Another Tsukuru Node is using this database. Close it and start Tsukuru again."
	wantWebView2 = "Tsukuru needs the Microsoft Edge WebView2 Runtime, which was not found. Install it and start Tsukuru again."
	wantConfig   = "Tsukuru refused its configuration. Check the TSUKURU_ environment variables."
	wantError    = "Tsukuru stopped because of an error."
	wantTitle    = "Tsukuru"
)

var closedSet = []string{wantPort, wantLease, wantWebView2, wantConfig, wantError}

// alerts records dialogs into the same ordered log as Quit.
type alerts struct {
	mu     sync.Mutex
	titles []string
	texts  []string
	ev     *events
}

func newAlerts(ev *events) *alerts { return &alerts{ev: ev} }

func (a *alerts) alert(title, text string) {
	a.mu.Lock()
	a.titles = append(a.titles, title)
	a.texts = append(a.texts, text)
	a.mu.Unlock()
	a.ev.add("alert")
}

func (a *alerts) shown() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.texts...)
}

// serveWith runs Serve against a probe result and a Run exit code and returns
// what was shown, in order with Quit.
func serveWith(t *testing.T, probeErr error, runExit int) (*alerts, *events, int, *bool) {
	t.Helper()
	ev := &events{}
	al := newAlerts(ev)
	ran := false
	s := New()
	s.Probe = func(string) error { return probeErr }
	s.Run = func(context.Context, nodeapp.Options) int { ran = true; return runExit }
	s.Alert = al.alert
	quit := make(chan int, 1)
	s.Quit = func(e int) { ev.add("quit"); quit <- e }
	s.Serve(context.Background(), &fakeWindow{})
	return al, ev, recv(t, quit), &ran
}

// DS-4.S1 + DS-3.S3: a lease held by another Node shows the lease text, once,
// before the process exits non-zero.
func TestDialogForLeaseHeldExit3(t *testing.T) {
	title, text, show := dialogFor(3, false)
	if !show || title != wantTitle || text != wantLease {
		t.Errorf("dialogFor(3) = %q %q %v", title, text, show)
	}
	al, ev, quit, _ := serveWith(t, nil, 3)
	if got := al.shown(); len(got) != 1 || got[0] != wantLease {
		t.Errorf("shown = %q, want the lease text once", got)
	}
	if quit != 3 {
		t.Errorf("Quit(%d), want 3", quit)
	}
	if got := ev.all(); got != "alert|quit" {
		t.Errorf("order = %q, want alert|quit", got)
	}
}

// DS-4.S2 (via the injected probe): a busy port selects the port dialog, exits
// non-zero and never starts Run. Another probe failure is only generic.
func TestPortBusyProbeSelectsPortDialog(t *testing.T) {
	al, _, quit, ran := serveWith(t, ErrPortBusy, 0)
	if got := al.shown(); len(got) != 1 || got[0] != wantPort {
		t.Errorf("shown = %q, want the port text once", got)
	}
	if *ran {
		t.Error("Run was called with a busy port")
	}
	if quit != ExitPortBusy {
		t.Errorf("Quit(%d), want %d", quit, ExitPortBusy)
	}

	al, _, quit, ran = serveWith(t, context.DeadlineExceeded, 0)
	if got := al.shown(); len(got) != 1 || got[0] != wantError {
		t.Errorf("other probe failure shown = %q, want the generic text", got)
	}
	if *ran || quit != 1 {
		t.Errorf("ran=%v quit=%d, want not run and exit 1", *ran, quit)
	}
}

// DS-4.S3: exit 1 is the generic text; any unknown non-zero code is too.
func TestExit1Other(t *testing.T) {
	for _, code := range []int{1, 7, -1} {
		al, _, quit, _ := serveWith(t, nil, code)
		if got := al.shown(); len(got) != 1 || got[0] != wantError {
			t.Errorf("exit %d shown = %q, want the generic text", code, got)
		}
		if quit != code {
			t.Errorf("Quit(%d), want %d", quit, code)
		}
	}
}

// DS-4.S3: exit 2 (configuration refused) has its own text.
func TestExit2SelectGenericAndConfigTexts(t *testing.T) {
	al, _, quit, _ := serveWith(t, nil, 2)
	if got := al.shown(); len(got) != 1 || got[0] != wantConfig {
		t.Errorf("exit 2 shown = %q, want the configuration text", got)
	}
	if quit != 2 {
		t.Errorf("Quit(%d), want 2", quit)
	}
}

// DS-4.S4: a clean exit shows nothing.
func TestExit0AfterReadyNoDialog(t *testing.T) {
	al, ev, quit, _ := serveWith(t, nil, 0)
	if got := al.shown(); len(got) != 0 {
		t.Errorf("exit 0 shown %q, want no dialog", got)
	}
	if quit != 0 || ev.all() != "quit" {
		t.Errorf("quit=%d order=%q, want 0 and just quit", quit, ev.all())
	}
	if _, _, show := dialogFor(0, false); show {
		t.Error("dialogFor(0) must not show")
	}
}

// DS-5.S2/S3 at the dialog level: after a user close nothing is shown, whatever
// the exit code.
func TestUserCloseNeverShowsADialog(t *testing.T) {
	for _, code := range []int{0, 1, 2, 3, ExitPortBusy, ExitNoWebView2} {
		if _, _, show := dialogFor(code, true); show {
			t.Errorf("dialogFor(%d, closing) shows a dialog", code)
		}
	}
	for _, exit := range []int{0, 1} {
		r := newDrainRig(exit)
		al := newAlerts(r.ev)
		r.s.Alert = al.alert
		r.start(t)
		r.s.OnClose()
		close(r.release)
		recv(t, r.quit)
		r.wait(t)
		if got := al.shown(); len(got) != 0 {
			t.Errorf("run exit %d after a close shown %q, want nothing", exit, got)
		}
	}
}

// A nil Alert (headless default) must not panic.
func TestNilAlertIsHarmless(t *testing.T) {
	s := New()
	s.Probe = func(string) error { return nil }
	s.Run = func(context.Context, nodeapp.Options) int { return 3 }
	if exit := s.Serve(context.Background(), &fakeWindow{}); exit != 3 {
		t.Errorf("Serve = %d, want 3", exit)
	}
}

// DS-4.S8 / D10: a missing runtime shows its dialog and nothing else starts.
func TestWebView2MissingNeverStartsRun(t *testing.T) {
	ev := &events{}
	al := newAlerts(ev)
	probed, ran := false, false
	s := New()
	s.Alert = al.alert
	s.WebView2 = func() bool { return false }
	s.Probe = func(string) error { probed = true; return nil }
	s.Run = func(context.Context, nodeapp.Options) int { ran = true; return 0 }
	exit, ok := s.Preflight()
	if ok || exit != ExitNoWebView2 {
		t.Errorf("Preflight = %d, %v, want %d, false", exit, ok, ExitNoWebView2)
	}
	if got := al.shown(); len(got) != 1 || got[0] != wantWebView2 {
		t.Errorf("shown = %q, want the WebView2 text once", got)
	}
	if probed || ran {
		t.Errorf("probed=%v ran=%v after a missing runtime", probed, ran)
	}
}

// With the runtime present, or an unwired detector, Preflight behaves as the
// detector says; present shows nothing.
func TestPreflightPassesWhenRuntimePresentAndFailsClosedWhenUnwired(t *testing.T) {
	ev := &events{}
	al := newAlerts(ev)
	s := New()
	s.Alert = al.alert
	s.WebView2 = func() bool { return true }
	if exit, ok := s.Preflight(); !ok || exit != 0 || len(al.shown()) != 0 {
		t.Errorf("present: exit=%d ok=%v shown=%q", exit, ok, al.shown())
	}
	s.WebView2 = nil
	if exit, ok := s.Preflight(); ok || exit != ExitNoWebView2 {
		t.Errorf("unwired detector: exit=%d ok=%v, want a failed check", exit, ok)
	}
}

// DS-4.S5 + DS-2.S2 + G-SEC: every reachable dialog is one of the five fixed
// texts, with no path separator, scheme, or digits beyond the port.
func TestDialogTextsHaveNoPathNoSchemeNoErrorNoDigitsBeyondPort(t *testing.T) {
	seen := map[string]bool{}
	for code := -3; code <= 12; code++ {
		title, text, show := dialogFor(code, false)
		if !show {
			if code != 0 {
				t.Errorf("dialogFor(%d) shows nothing for a failure", code)
			}
			continue
		}
		if title != wantTitle {
			t.Errorf("dialogFor(%d) title = %q", code, title)
		}
		seen[text] = true
		if !contains(closedSet, text) {
			t.Errorf("dialogFor(%d) = %q is outside the closed set", code, text)
		}
		for _, bad := range []string{"://", "\\", "/", ":\\", "%", "{", "}", "ZXCV"} {
			if strings.Contains(text, bad) {
				t.Errorf("text %q contains %q", text, bad)
			}
		}
		port := Addr[strings.LastIndex(Addr, ":")+1:]
		// The port and the product name "WebView2" are the only digits allowed.
		bare := strings.ReplaceAll(strings.ReplaceAll(text, port, ""), "WebView2", "")
		if digits := regexp.MustCompile(`\d`).FindString(bare); digits != "" {
			t.Errorf("text %q has digits beyond the port", text)
		}
	}
	for _, want := range closedSet {
		if !seen[want] {
			t.Errorf("text %q is never selected by any code", want)
		}
	}
}

func contains(set []string, s string) bool {
	for _, x := range set {
		if x == s {
			return true
		}
	}
	return false
}

// G-SEC: the formatter takes no error or string, and the dialog source never
// formats, wraps or reads the environment, so nothing can leak into a text.
func TestDialogSourceHasNoInterpolation(t *testing.T) {
	fset := token.NewFileSet()
	af, err := parser.ParseFile(fset, "dialog.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, im := range af.Imports {
		if p, _ := strconv.Unquote(im.Path.Value); p != "" {
			t.Errorf("dialog.go imports %q: the closed set needs no imports", p)
		}
	}
	found := false
	for _, d := range af.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "dialogFor" {
			continue
		}
		found = true
		var kinds []string
		for _, p := range fn.Type.Params.List {
			kinds = append(kinds, p.Type.(*ast.Ident).Name)
		}
		if strings.Join(kinds, ",") != "int,bool" {
			t.Errorf("dialogFor params = %v, want (int, bool)", kinds)
		}
	}
	if !found {
		t.Fatal("dialogFor not found in dialog.go")
	}
}
