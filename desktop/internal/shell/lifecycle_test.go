package shell

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"tsukuru/node/nodeapp"
)

// events is an ordered log shared by the fake Run, the fake window and Quit.
type events struct {
	mu  sync.Mutex
	log []string
}

func (e *events) add(s string) { e.mu.Lock(); e.log = append(e.log, s); e.mu.Unlock() }
func (e *events) all() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return strings.Join(e.log, "|")
}

// drainRig is a Shell whose Run blocks until released, like a Node that is
// draining its agents.
type drainRig struct {
	s       *Shell
	w       *fakeWindow
	ev      *events
	runCtx  chan context.Context
	release chan struct{}
	quit    chan int
	done    chan int
	runs    int
}

func newDrainRig(exit int) *drainRig {
	r := &drainRig{
		w: &fakeWindow{}, ev: &events{},
		runCtx: make(chan context.Context, 1), release: make(chan struct{}),
		quit: make(chan int, 4), done: make(chan int, 1),
	}
	r.s = New()
	r.s.Probe = func(string) error { return nil }
	r.s.Run = func(ctx context.Context, _ nodeapp.Options) int {
		r.runs++
		r.runCtx <- ctx
		<-ctx.Done()
		<-r.release
		r.ev.add("run-returned")
		return exit
	}
	r.s.Quit = func(e int) {
		r.ev.add("quit")
		r.quit <- e
	}
	return r
}

// start runs Serve in the background and waits until Run is blocking.
func (r *drainRig) start(t *testing.T) context.Context {
	t.Helper()
	go func() { r.done <- r.s.Serve(context.Background(), r.w) }()
	select {
	case ctx := <-r.runCtx:
		return ctx
	case <-time.After(2 * time.Second):
		t.Fatal("Run was never called")
		return nil
	}
}

func (r *drainRig) wait(t *testing.T) int {
	t.Helper()
	select {
	case e := <-r.done:
		return e
	case <-time.After(2 * time.Second):
		t.Fatal("Serve did not return")
		return 0
	}
}

func (r *drainRig) noQuitYet(t *testing.T) {
	t.Helper()
	select {
	case e := <-r.quit:
		t.Fatalf("Quit(%d) called before Run returned", e)
	case <-time.After(60 * time.Millisecond):
	}
}

// recv reads one exit code or fails: a missing Quit must not hang the suite.
func recv(t *testing.T, ch <-chan int) int {
	t.Helper()
	select {
	case e := <-ch:
		return e
	case <-time.After(2 * time.Second):
		t.Error("Quit was never called")
		return -1
	}
}

func titles(w *fakeWindow) []string {
	var out []string
	for _, c := range w.log() {
		if strings.HasPrefix(c, "title:") {
			out = append(out, strings.TrimPrefix(c, "title:"))
		}
	}
	return out
}

// DS-5.S1: the first close cancels the Node's ctx, shows the closing title,
// keeps the window open and does not quit while Run is still draining.
func TestCloseCancelsCtxRequestsClosingTitleAndDoesNotQuit(t *testing.T) {
	r := newDrainRig(0)
	ctx := r.start(t)
	if ctx.Err() != nil {
		t.Fatal("ctx cancelled before any close")
	}
	if veto := r.s.OnClose(); !veto {
		t.Error("the first close must be vetoed (window stays open)")
	}
	if ctx.Err() == nil {
		t.Error("the first close must cancel the Node's context")
	}
	if got := titles(r.w); len(got) != 1 || got[0] != ClosingTitle {
		t.Errorf("titles = %q, want [%q]", got, ClosingTitle)
	}
	r.noQuitYet(t)
	close(r.release)
	r.wait(t)
}

// D9: closes during the drain are vetoed and do nothing else.
func TestSecondCloseWhileDrainingIsCancelled(t *testing.T) {
	r := newDrainRig(0)
	r.start(t)
	r.s.OnClose()
	if veto := r.s.OnClose(); !veto {
		t.Error("a close while draining must be vetoed")
	}
	if veto := r.s.OnClose(); !veto {
		t.Error("every later close must be vetoed")
	}
	if got := titles(r.w); len(got) != 1 {
		t.Errorf("title set %d times, want once: %q", len(got), got)
	}
	r.noQuitYet(t)
	close(r.release)
	r.wait(t)
}

// DS-5.S1 order + DS-5.S2: Quit comes only after Run returned, with exit 0.
// (No dialog after a user close: see TestUserCloseNeverShowsADialog.)
func TestRunZeroAfterCloseExitsZeroNoDialog(t *testing.T) {
	r := newDrainRig(0)
	r.start(t)
	r.s.OnClose()
	close(r.release)
	if got := recv(t, r.quit); got != 0 {
		t.Errorf("Quit(%d), want 0", got)
	}
	if exit := r.wait(t); exit != 0 {
		t.Errorf("Serve = %d, want 0", exit)
	}
	if got := r.ev.all(); got != "run-returned|quit" {
		t.Errorf("order = %q, want run-returned|quit", got)
	}
}

// DS-5.S3: a failing Node during the drain exits non-zero and shows nothing
// but the closing title (no error text, no code).
func TestRunOneDuringDrainExitsNonZeroNoSecretDialog(t *testing.T) {
	r := newDrainRig(1)
	r.start(t)
	r.s.OnClose()
	close(r.release)
	if got := recv(t, r.quit); got != 1 {
		t.Errorf("Quit(%d), want 1", got)
	}
	r.wait(t)
	for _, c := range r.w.log() {
		if strings.Contains(c, secretCode) || (strings.HasPrefix(c, "title:") && c != "title:"+ClosingTitle) {
			t.Errorf("unexpected window call %q", c)
		}
	}
}

// A close the shell cannot drain (Run is not running yet, or already done)
// must go through, or the app could never exit.
func TestCloseBeforeStartAndAfterRunReturnedIsAllowed(t *testing.T) {
	s := New()
	if veto := s.OnClose(); veto {
		t.Error("a close before Serve must be allowed")
	}
	r := newDrainRig(0)
	r.start(t)
	r.s.OnClose()
	close(r.release)
	recv(t, r.quit)
	r.wait(t)
	if veto := r.s.OnClose(); veto {
		t.Error("a close after Run returned must be allowed (it is our own Quit)")
	}
}

// Run ending by itself (no close) still quits with its exit code.
func TestRunEndingWithoutCloseQuitsWithItsExit(t *testing.T) {
	var o nodeapp.Options
	s := fakeShell(&o, 3)
	got := make(chan int, 1)
	s.Quit = func(e int) { got <- e }
	if exit := s.Serve(context.Background(), &fakeWindow{}); exit != 3 {
		t.Errorf("Serve = %d, want 3", exit)
	}
	if e := recv(t, got); e != 3 {
		t.Errorf("Quit(%d), want 3", e)
	}
}

// A busy port never starts Run and still quits with a non-zero exit.
func TestBusyPortQuitsNonZeroWithoutRun(t *testing.T) {
	ran := false
	s := New()
	s.Probe = func(string) error { return ErrPortBusy }
	s.Run = func(context.Context, nodeapp.Options) int { ran = true; return 0 }
	got := make(chan int, 1)
	s.Quit = func(e int) { got <- e }
	if exit := s.Serve(context.Background(), &fakeWindow{}); exit == 0 || ran {
		t.Errorf("exit=%d ran=%v", exit, ran)
	}
	if e := recv(t, got); e == 0 {
		t.Error("Quit(0) after a busy port")
	}
}

// DS-3.S2: a second launch restores and focuses the window once and never
// starts a second Run.
func TestSecondInstanceSignalFocusesOnceAndNeverStartsRunAgain(t *testing.T) {
	r := newDrainRig(0)
	r.start(t)
	r.s.OnSecondInstance()
	if got := strings.Join(r.w.log(), "|"); got != "restore|focus" {
		t.Errorf("window calls = %q, want restore|focus", got)
	}
	if r.runs != 1 {
		t.Errorf("Run called %d times, want 1", r.runs)
	}
	r.s.OnClose()
	close(r.release)
	r.wait(t)
}

// D10: the second-instance path never touches the port probe or the Node,
// and is harmless before the window exists.
func TestSingleInstanceCheckedBeforeNodeStart(t *testing.T) {
	probed, ran := false, false
	s := New()
	s.Probe = func(string) error { probed = true; return nil }
	s.Run = func(context.Context, nodeapp.Options) int { ran = true; return 0 }
	s.OnSecondInstance()
	if probed || ran {
		t.Errorf("probed=%v ran=%v after a second-instance signal", probed, ran)
	}
}

// DS-3.S3: a Node refusing with exit 3 (lease held by another Node) is not a
// second desktop instance: the window is never focused for it.
func TestLeaseHeldByNonShellNodeUsesLeaseDialogNotFocus(t *testing.T) {
	w := &fakeWindow{}
	s := New()
	s.Probe = func(string) error { return nil }
	s.Run = func(context.Context, nodeapp.Options) int { return 3 }
	al := newAlerts(&events{})
	s.Alert = al.alert
	got := make(chan int, 1)
	s.Quit = func(e int) { got <- e }
	if exit := s.Serve(context.Background(), w); exit != 3 {
		t.Errorf("Serve = %d, want 3", exit)
	}
	if shown := al.shown(); len(shown) != 1 || shown[0] != wantLease {
		t.Errorf("dialogs = %q, want the lease text once", shown)
	}
	for _, c := range w.log() {
		if c == "focus" || c == "restore" {
			t.Errorf("window %s for a lease refusal", c)
		}
	}
	if e := recv(t, got); e != 3 {
		t.Errorf("Quit(%d), want 3", e)
	}
}

// A-S2: every request that reaches Wails' asset server is refused.
func TestAssetMiddlewareDeniesEveryRequest(t *testing.T) {
	called := false
	next := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true })
	h := DenyAll(next)
	cases := []struct{ method, target string }{
		{"GET", "/"},
		{"GET", "/index.html"},
		{"POST", "/wails/runtime"},
		{"GET", "/wails/runtime?object=2&method=2"},
		{"PUT", "/wails/runtime"},
		{"DELETE", "/anything"},
		{"OPTIONS", "/wails/runtime"},
		{"HEAD", "/wails/flags"},
		{"GET", "/wails/runtime.js"},
	}
	for _, c := range cases {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(c.method, "http://wails.localhost"+c.target, strings.NewReader("{}")))
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s %s = %d, want 403", c.method, c.target, rec.Code)
		}
		if strings.Contains(rec.Body.String(), "wails") {
			t.Errorf("%s %s: body echoes the request: %q", c.method, c.target, rec.Body.String())
		}
	}
	if called {
		t.Error("next handler was called")
	}
}
