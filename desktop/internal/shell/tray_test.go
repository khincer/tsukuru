package shell

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf16"
)

// fakeNotifier records toasts on a channel so a test can wait for the
// goroutine that sends them.
type fakeNotifier struct {
	sent chan Toast
	err  error
	// onCall runs before every send (the D9 lock probe).
	onCall func()
}

func newFakeNotifier() *fakeNotifier { return &fakeNotifier{sent: make(chan Toast, 16)} }

func (n *fakeNotifier) Send(t Toast) error {
	if n.onCall != nil {
		n.onCall()
	}
	n.sent <- t
	return n.err
}

// fakeMarker is a Marker that counts Mark calls.
type fakeMarker struct {
	mu      sync.Mutex
	seen    bool
	markErr error
	marks   chan struct{}
}

func newFakeMarker(seen bool) *fakeMarker {
	return &fakeMarker{seen: seen, marks: make(chan struct{}, 4)}
}

func (m *fakeMarker) Seen() bool { m.mu.Lock(); defer m.mu.Unlock(); return m.seen }
func (m *fakeMarker) Mark() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.marks <- struct{}{}
	if m.markErr == nil {
		m.seen = true
	}
	return m.markErr
}

// trayRig is a drainRig whose Shell runs in tray mode with a fake tray factory.
type trayRig struct {
	*drainRig
	menu     TrayMenu
	created  int
	n        *fakeNotifier
	m        *fakeMarker
	logged   []string
	logMu    sync.Mutex
	lockMiss chan string
}

func newTrayRig(t *testing.T, exit int) *trayRig {
	t.Helper()
	r := &trayRig{drainRig: newDrainRig(exit), n: newFakeNotifier(), m: newFakeMarker(false), lockMiss: make(chan string, 8)}
	r.s.Marker = r.m
	r.s.SetNotifier(r.n)
	r.s.Log = func(msg string) { r.logMu.Lock(); r.logged = append(r.logged, msg); r.logMu.Unlock() }
	// D9: neither the window nor the notifier may be called with a shell lock held.
	probe := func() {
		if !r.s.mu.TryLock() {
			r.lockMiss <- "Shell.mu held during a Window or Notifier call"
			return
		}
		r.s.mu.Unlock()
	}
	r.w.onCall, r.n.onCall = probe, probe
	r.s.InstallTray(func(m TrayMenu) error { r.created++; r.menu = m; return nil })
	return r
}

func (r *trayRig) noLockViolation(t *testing.T) {
	t.Helper()
	select {
	case msg := <-r.lockMiss:
		t.Error(msg)
	default:
	}
}

func (r *trayRig) waitToast(t *testing.T) Toast {
	t.Helper()
	select {
	case tt := <-r.n.sent:
		return tt
	case <-time.After(2 * time.Second):
		t.Fatal("no toast sent")
		return Toast{}
	}
}

func (r *trayRig) noToast(t *testing.T) {
	t.Helper()
	select {
	case tt := <-r.n.sent:
		t.Fatalf("unexpected toast %+v", tt)
	case <-time.After(80 * time.Millisecond):
	}
}

func (r *trayRig) waitMark(t *testing.T) {
	t.Helper()
	select {
	case <-r.m.marks:
	case <-time.After(2 * time.Second):
		t.Fatal("marker was never written")
	}
}

func (r *trayRig) noMark(t *testing.T) {
	t.Helper()
	select {
	case <-r.m.marks:
		t.Fatal("marker written")
	case <-time.After(80 * time.Millisecond):
	}
}

func (r *trayRig) logText() string {
	r.logMu.Lock()
	defer r.logMu.Unlock()
	return strings.Join(r.logged, "|")
}

func (r *trayRig) finish(t *testing.T) {
	t.Helper()
	r.s.OnTrayQuit()
	close(r.release)
	r.wait(t)
}

func calls(w *fakeWindow) string { return strings.Join(w.log(), "|") }

// DT-1.S1/S2: one tray with both icons, the fixed tooltip and exactly Open, Quit.
func TestInstallTrayBuildsFixedMenu(t *testing.T) {
	r := newTrayRig(t, 0)
	if r.created != 1 {
		t.Fatalf("tray factory called %d times, want 1", r.created)
	}
	m := r.menu
	if len(m.Light) == 0 || len(m.Dark) == 0 {
		t.Error("both icons must be non-empty")
	}
	if m.Tooltip != "Tsukuru" {
		t.Errorf("tooltip = %q", m.Tooltip)
	}
	if n := len(utf16.Encode([]rune(m.Tooltip))); n > 127 {
		t.Errorf("tooltip is %d UTF-16 units, want <= 127", n)
	}
	if strings.Join(m.Items, "|") != "Open|Quit" {
		t.Errorf("items = %q, want Open|Quit", m.Items)
	}
	if m.OnClick == nil || m.OnOpen == nil || m.OnQuit == nil {
		t.Error("click, open and quit handlers must be set")
	}
}

// DT-3.S1: a tray that cannot be created leaves close-stops-the-Node, never hides
// and never notices.
func TestTrayFactoryErrorFallsBackToCloseStopsNode(t *testing.T) {
	r := newDrainRig(0)
	n, m := newFakeNotifier(), newFakeMarker(false)
	r.s.Marker, r.s.Log = m, func(string) {}
	r.s.SetNotifier(n)
	r.s.InstallTray(func(TrayMenu) error { return errors.New("no tray") })
	ctx := r.start(t)
	if veto := r.s.OnClose(); !veto {
		t.Error("the first close drains and is vetoed until Run returns")
	}
	if ctx.Err() == nil {
		t.Error("fallback close must cancel the Node's context (DS-5'.S8)")
	}
	if got := titles(r.w); len(got) != 1 || got[0] != ClosingTitle {
		t.Errorf("titles = %q", got)
	}
	if strings.Contains(calls(r.w), "hide") {
		t.Errorf("fallback hid the window: %s", calls(r.w))
	}
	select { // DT-3.S2
	case tt := <-n.sent:
		t.Errorf("fallback sent a notice: %+v", tt)
	case <-time.After(80 * time.Millisecond):
	}
	close(r.release)
	r.wait(t)
}

// DT-3: the only failure the shell can see is its own icon precondition.
func TestMissingIconFallsBack(t *testing.T) {
	r := newDrainRig(0)
	r.s.icons = func() ([]byte, []byte) { return nil, []byte{1} }
	called := false
	r.s.InstallTray(func(TrayMenu) error { called = true; return nil })
	if called {
		t.Error("the factory must not run without both icons")
	}
	ctx := r.start(t)
	r.s.OnClose()
	if ctx.Err() == nil {
		t.Error("no tray: close must drain")
	}
	close(r.release)
	r.wait(t)
}

// DS-5'.S1/S2: close is cancelled and hides; the Node keeps running; many
// close/show cycles never restart it.
func TestCloseHidesAndKeepsNodeRunning(t *testing.T) {
	r := newTrayRig(t, 0)
	ctx := r.start(t)
	for i := 0; i < 3; i++ {
		if veto := r.s.OnClose(); !veto {
			t.Fatal("close must be vetoed in tray mode")
		}
		if ctx.Err() != nil {
			t.Fatal("close must not cancel the Node's context")
		}
		r.menu.OnOpen()
	}
	want := "hide|show|restore|focus|hide|show|restore|focus|hide|show|restore|focus"
	if got := calls(r.w); got != want {
		t.Errorf("window calls = %q, want %q", got, want)
	}
	if r.runs != 1 {
		t.Errorf("Run called %d times, want 1", r.runs)
	}
	if len(titles(r.w)) != 0 {
		t.Errorf("closing title set while hiding: %q", titles(r.w))
	}
	r.noLockViolation(t)
	r.finish(t)
}

// DT-2.S1/S2: tray click and Open both show, restore and focus a hidden window.
func TestTrayClickAndOpenShowRestoreFocus(t *testing.T) {
	for name, pick := range map[string]func(TrayMenu) func(){
		"click": func(m TrayMenu) func() { return m.OnClick },
		"open":  func(m TrayMenu) func() { return m.OnOpen },
	} {
		t.Run(name, func(t *testing.T) {
			r := newTrayRig(t, 0)
			r.start(t)
			r.s.OnClose()
			pick(r.menu)()
			if got := calls(r.w); got != "hide|show|restore|focus" {
				t.Errorf("window calls = %q", got)
			}
			r.noLockViolation(t)
			r.finish(t)
		})
	}
}

// DT-2.S3: a visible window is only focused, never shown again.
func TestTrayClickOnVisibleWindowOnlyFocuses(t *testing.T) {
	r := newTrayRig(t, 0)
	r.start(t)
	r.menu.OnClick()
	if got := calls(r.w); got != "restore|focus" {
		t.Errorf("window calls = %q, want restore|focus", got)
	}
	r.finish(t)
}

// DT-4.S1 + DS-5'.S3: Quit drains exactly once; exit only after Run returns.
func TestQuitDrainsOnceAndExitsAfterRun(t *testing.T) {
	r := newTrayRig(t, 0)
	ctx := r.start(t)
	r.menu.OnQuit()
	if ctx.Err() == nil {
		t.Error("Quit must cancel the Node's context")
	}
	r.menu.OnQuit() // ignored
	if got := titles(r.w); len(got) != 1 || got[0] != ClosingTitle {
		t.Errorf("titles = %q, want the closing title once", got)
	}
	r.noQuitYet(t)
	close(r.release)
	if got := recv(t, r.quit); got != 0 {
		t.Errorf("Quit(%d), want 0", got)
	}
	if got := r.ev.all(); got != "run-returned|quit" {
		t.Errorf("order = %q", got)
	}
	r.wait(t)
	r.noLockViolation(t)
}

// DT-4.S2: Quit while hidden shows the window so the drain is visible.
func TestQuitWhileHiddenShowsClosingView(t *testing.T) {
	r := newTrayRig(t, 0)
	r.start(t)
	r.s.OnClose()
	r.menu.OnQuit()
	if got := calls(r.w); got != "hide|show|title:"+ClosingTitle {
		t.Errorf("window calls = %q", got)
	}
	r.noLockViolation(t)
	close(r.release)
	r.wait(t)
}

// Quit before the Node started has nothing to drain: leave at once.
func TestQuitBeforeNodeStartedQuitsDirectly(t *testing.T) {
	r := newTrayRig(t, 0)
	r.menu.OnQuit()
	if got := recv(t, r.quit); got != 0 {
		t.Errorf("Quit(%d), want 0", got)
	}
	r.menu.OnQuit() // still harmless
}

// DS-5'.S4: a close during the drain is cancelled with no hide and no new cancel.
func TestCloseDuringTrayDrainIsInertVeto(t *testing.T) {
	r := newTrayRig(t, 0)
	r.start(t)
	r.menu.OnQuit()
	before := calls(r.w)
	if veto := r.s.OnClose(); !veto {
		t.Error("a close while draining must be vetoed")
	}
	if calls(r.w) != before {
		t.Errorf("close during drain touched the window: %q", calls(r.w))
	}
	r.noQuitYet(t)
	close(r.release)
	r.wait(t)
}

// DS-5'.S5/S6: exit codes after Quit map as before, no secret in the window.
func TestExitCodeAfterQuit(t *testing.T) {
	for _, code := range []int{0, 1} {
		r := newTrayRig(t, code)
		r.start(t)
		r.menu.OnQuit()
		close(r.release)
		if got := recv(t, r.quit); got != code {
			t.Errorf("Quit(%d), want %d", got, code)
		}
		r.wait(t)
		for _, c := range r.w.log() {
			if strings.Contains(c, secretCode) {
				t.Errorf("secret in %q", c)
			}
		}
	}
}

// DS-5'.S7: Run ending on its own while hidden still quits with its code.
func TestRunEndsWhileHiddenQuits(t *testing.T) {
	r := newTrayRig(t, 3)
	r.start(t)
	r.s.OnClose()
	// A lost lease ends the fake Run without a drain: cancelling its context
	// and releasing it is all the fake needs.
	r.s.mu.Lock()
	cancel := r.s.cancel
	r.s.mu.Unlock()
	cancel()
	close(r.release)
	if got := recv(t, r.quit); got != 3 {
		t.Errorf("Quit(%d), want 3", got)
	}
	r.wait(t)
}

// DS-3'.S1: a relaunch of a hidden window shows, restores and focuses once.
func TestSecondInstanceShowsHiddenWindow(t *testing.T) {
	r := newTrayRig(t, 0)
	r.start(t)
	r.s.OnClose()
	r.s.OnSecondInstance()
	if got := calls(r.w); got != "hide|show|restore|focus" {
		t.Errorf("window calls = %q", got)
	}
	if r.runs != 1 {
		t.Errorf("Run called %d times", r.runs)
	}
	r.noLockViolation(t)
	r.finish(t)
}

// DS-3'.S3: a relaunch during the drain keeps the closing view and never hides.
func TestSecondInstanceDuringDrainKeepsClosingView(t *testing.T) {
	r := newTrayRig(t, 0)
	r.start(t)
	r.s.OnClose()
	r.menu.OnQuit()
	r.s.OnSecondInstance()
	got := calls(r.w)
	if strings.Count(got, "title:") != 1 || strings.Count(got, "hide") != 1 || strings.Contains(got, "url:") {
		t.Errorf("window calls = %q", got)
	}
	close(r.release)
	r.wait(t)
}

// DT-5.S1: the first hide sends the fixed notice and writes the marker.
func TestFirstHideSendsNoticeAndMarks(t *testing.T) {
	r := newTrayRig(t, 0)
	r.start(t)
	r.s.OnClose()
	tt := r.waitToast(t)
	if tt.Title != ToastTitle || tt.Body != FirstHideText {
		t.Errorf("toast = %+v", tt)
	}
	if FirstHideText != "Tsukuru is still running in the tray. Quit it from the tray menu." {
		t.Errorf("FirstHideText = %q", FirstHideText)
	}
	r.waitMark(t)
	r.noLockViolation(t)
	r.finish(t)
}

// DT-5.S2: a second hide in the same run sends nothing.
func TestSecondHideSendsNoNotice(t *testing.T) {
	r := newTrayRig(t, 0)
	r.start(t)
	r.s.OnClose()
	r.waitToast(t)
	r.waitMark(t)
	r.menu.OnOpen()
	r.s.OnClose()
	r.noToast(t)
	r.finish(t)
}

// DT-5.S3: a marker from an earlier run suppresses the notice.
func TestHideWithExistingMarkerSendsNoNotice(t *testing.T) {
	r := newTrayRig(t, 0)
	r.m.seen = true
	r.start(t)
	r.s.OnClose()
	r.noToast(t)
	r.noMark(t)
	if got := calls(r.w); got != "hide" {
		t.Errorf("window calls = %q", got)
	}
	r.finish(t)
}

// DT-5.S4: an unwritable marker still hides, shows no dialog, and the notice
// is not repeated in the same run.
func TestUnwritableMarkerStillHidesNoRepeat(t *testing.T) {
	r := newTrayRig(t, 0)
	r.m.markErr = errors.New("read-only")
	al := newAlerts(&events{})
	r.s.Alert = al.alert
	r.start(t)
	r.s.OnClose()
	r.waitToast(t)
	r.waitMark(t)
	r.menu.OnOpen()
	r.s.OnClose()
	r.noToast(t)
	if shown := al.shown(); len(shown) != 0 {
		t.Errorf("dialogs = %q, want none", shown)
	}
	if got := calls(r.w); !strings.HasPrefix(got, "hide|show|restore|focus|hide") {
		t.Errorf("window calls = %q", got)
	}
	r.finish(t)
}

// No marker at all (no safe base) behaves like an unwritable one.
func TestNilMarkerSendsNoticeOncePerRun(t *testing.T) {
	r := newTrayRig(t, 0)
	r.s.Marker = nil
	r.start(t)
	r.s.OnClose()
	r.waitToast(t)
	r.menu.OnOpen()
	r.s.OnClose()
	r.noToast(t)
	r.finish(t)
}

// DT-5.S7: a notifier error is logged without payload; the hide completes and
// the marker policy still applies (A5).
func TestNotifierErrorLoggedWithoutPayload(t *testing.T) {
	r := newTrayRig(t, 0)
	r.n.err = errors.New("boom " + secretCode)
	r.start(t)
	r.s.OnClose()
	r.waitToast(t)
	r.waitMark(t)
	time.Sleep(50 * time.Millisecond)
	log := r.logText()
	if log == "" {
		t.Error("the failure must be logged")
	}
	for _, bad := range []string{secretCode, FirstHideText, "boom"} {
		if strings.Contains(log, bad) {
			t.Errorf("log %q carries %q", log, bad)
		}
	}
	if got := calls(r.w); got != "hide" {
		t.Errorf("window calls = %q", got)
	}
	r.finish(t)
}

// No notifier: hiding works, nothing is sent, the marker is left for a later run.
func TestHideWithoutNotifier(t *testing.T) {
	r := newTrayRig(t, 0)
	r.s.SetNotifier(nil)
	r.start(t)
	r.s.OnClose()
	r.noMark(t)
	if got := calls(r.w); got != "hide" {
		t.Errorf("window calls = %q", got)
	}
	r.finish(t)
}
