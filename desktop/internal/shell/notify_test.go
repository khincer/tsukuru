package shell

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"tsukuru/node/nodeapp"
)

// fakeClock is a Clock whose time only moves when a test says so. Advance fires
// the timers that fall due, in order, on the calling goroutine.
type fakeClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []*fakeTimer
}

type fakeTimer struct {
	at      time.Time
	f       func()
	stopped bool
}

func newFakeClock() *fakeClock { return &fakeClock{now: time.Unix(1_000_000, 0)} }

func (c *fakeClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now }

func (c *fakeClock) AfterFunc(d time.Duration, f func()) func() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := &fakeTimer{at: c.now.Add(d), f: f}
	c.timers = append(c.timers, t)
	return func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		was := !t.stopped
		t.stopped = true
		return was
	}
}

// pending counts the timers that are armed and not stopped.
func (c *fakeClock) pending() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, t := range c.timers {
		if !t.stopped {
			n++
		}
	}
	return n
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
	for {
		var due *fakeTimer
		c.mu.Lock()
		for _, t := range c.timers {
			if !t.stopped && !t.at.After(c.now) {
				due = t
				break
			}
		}
		if due != nil {
			due.stopped = true
		}
		c.mu.Unlock()
		if due == nil {
			return
		}
		due.f()
	}
}

// notifyRig is a tray rig whose approval policy runs on a fake clock, with the
// window attached the way Serve would.
type notifyRig struct {
	*trayRig
	clock *fakeClock
}

func newNotifyRig(t *testing.T) *notifyRig {
	t.Helper()
	r := &notifyRig{trayRig: newTrayRig(t, 0), clock: newFakeClock()}
	r.s.Clock = r.clock
	r.s.win = r.w
	return r
}

func (r *notifyRig) ask(ids ...string) {
	for _, id := range ids {
		r.s.OnApprovalAsked("session-"+id, id)
	}
}

func (r *notifyRig) resolve(ids ...string) {
	for _, id := range ids {
		r.s.OnApprovalResolved("session-"+id, id)
	}
}

// wantBody asserts the next toast, then that no other is waiting.
func (r *notifyRig) wantBody(t *testing.T, body string) {
	t.Helper()
	tt := r.waitToast(t)
	if tt.Body != body || tt.Title != "Tsukuru" || tt.ID != ApprovalsToastID {
		t.Errorf("toast = %+v, want body %q", tt, body)
	}
	r.noToast(t)
}

const (
	oneText = "An agent is waiting for your approval"
	twoText = "2 approvals waiting"
)

// AN-1.S1-S3, AN-4.S2: the closed texts, whatever the ids look like.
func TestToastTextIsClosedAndCarriesNoIdentifiers(t *testing.T) {
	r := newNotifyRig(t)
	sentinels := []string{secretCode, "TOKEN-9", "C:\\secret\\path"}
	r.s.OnApprovalAsked(sentinels[0], sentinels[1])
	tt := r.waitToast(t)
	if tt.Body != oneText || tt.Title != "Tsukuru" || tt.ID != "tsukuru-approvals" {
		t.Fatalf("toast = %+v", tt)
	}
	r.s.OnApprovalAsked("s2", sentinels[2])
	r.clock.Advance(10 * time.Second)
	tt2 := r.waitToast(t)
	if tt2.Body != twoText {
		t.Errorf("body = %q, want %q", tt2.Body, twoText)
	}
	for _, x := range []Toast{tt, tt2} {
		for _, s := range sentinels {
			if strings.Contains(x.ID+x.Title+x.Body, s) {
				t.Errorf("toast %+v leaks %q", x, s)
			}
		}
	}
	r.noLockViolation(t)
}

// AN-2.S1-S4, AN-6.S8: the window state at send time decides; the tray is irrelevant.
func TestToastSuppressedOnlyWhileVisibleAndFocused(t *testing.T) {
	cases := []struct {
		name                        string
		visible, focused, minimised bool
		noTray, sent                bool
	}{
		{"visible and focused", true, true, false, false, false},
		{"visible, not focused", true, false, false, false, true},
		{"hidden", false, false, false, false, true},
		{"minimised", true, true, true, false, true},
		{"fallback mode, unfocused", true, false, false, true, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newNotifyRig(t)
			r.s.tray = !c.noTray
			r.w.visible, r.w.focused, r.w.minimised = c.visible, c.focused, c.minimised
			r.ask("a")
			if c.sent {
				r.wantBody(t, oneText)
			} else {
				r.noToast(t)
			}
			r.noLockViolation(t)
		})
	}
}

// AN-2.S5: the window comes back into focus before a deferred toast fires.
func TestDeferredToastDroppedWhenWindowFocused(t *testing.T) {
	r := newNotifyRig(t)
	r.ask("a", "b")
	r.wantBody(t, oneText)
	r.w.visible, r.w.focused = true, true
	r.clock.Advance(10 * time.Second)
	r.noToast(t)
}

// AN-4.S6 (A3): an ask suppressed by focus stays open and is counted later.
func TestSuppressedAskStaysCounted(t *testing.T) {
	r := newNotifyRig(t)
	r.w.visible, r.w.focused = true, true
	r.ask("a")
	r.noToast(t)
	r.w.focused = false
	r.ask("b")
	r.wantBody(t, twoText)
}

// AN-3: coalescing and the 10 s rate limit, on the fake clock.
func TestToastRateLimitAndCoalescing(t *testing.T) {
	t.Run("first ask is immediate, a burst is one deferred toast", func(t *testing.T) {
		r := newNotifyRig(t)
		r.ask("a")
		r.wantBody(t, oneText)
		r.ask("b", "c", "d", "e", "f")
		r.noToast(t)
		r.clock.Advance(9 * time.Second)
		r.noToast(t)
		r.clock.Advance(time.Second)
		r.wantBody(t, "6 approvals waiting")
		if r.clock.pending() != 0 {
			t.Error("a timer is still armed")
		}
	})
	t.Run("after the window with nothing pending an ask is immediate", func(t *testing.T) {
		r := newNotifyRig(t)
		r.ask("a")
		r.wantBody(t, oneText)
		r.clock.Advance(11 * time.Second)
		r.ask("b")
		r.wantBody(t, twoText)
	})
	t.Run("no two toasts are closer than 10 s", func(t *testing.T) {
		r := newNotifyRig(t)
		var times []time.Time
		for i := 0; i < 8; i++ {
			r.ask(string(rune('a' + i)))
			r.clock.Advance(3 * time.Second)
			for len(r.n.sent) > 0 {
				<-r.n.sent
				times = append(times, r.clock.Now())
			}
		}
		for i := 1; i < len(times); i++ {
			// Now() is read after the Advance, so allow the 3 s step as slack.
			if times[i].Sub(times[i-1]) < 10*time.Second-3*time.Second {
				t.Errorf("toasts %d and %d only %v apart", i-1, i, times[i].Sub(times[i-1]))
			}
		}
		if len(times) < 2 {
			t.Errorf("only %d toasts for 8 asks over 24 s", len(times))
		}
	})
}

// visibleHook is a fakeWindow that runs once the first time deliver asks
// whether it is visible, inside the send.
type visibleHook struct {
	*fakeWindow
	mu   sync.Mutex
	once func()
}

func (w *visibleHook) Visible() bool {
	w.mu.Lock()
	f := w.once
	w.once = nil
	w.mu.Unlock()
	if f != nil {
		f()
	}
	return w.fakeWindow.Visible()
}

// AN-3: an ask that lands while the deferred toast is being sent (its timer
// already cleared, lastSent not yet moved) waits out the gap instead of
// sending a second toast at once.
func TestAskDuringDeferredSendWaitsOutTheGap(t *testing.T) {
	r := newNotifyRig(t)
	r.ask("a")
	r.wantBody(t, oneText)
	r.ask("b")

	done := make(chan struct{})
	r.s.win = &visibleHook{fakeWindow: r.w, once: func() {
		go func() { r.ask("c"); close(done) }()
		// Return only once the ask has taken its decision.
		for {
			r.s.apv.mu.Lock()
			_, in := r.s.apv.open["c"]
			r.s.apv.mu.Unlock()
			if in {
				return
			}
			time.Sleep(time.Millisecond)
		}
	}}
	r.clock.Advance(10 * time.Second)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("the late ask never returned")
	}
	r.wantBody(t, twoText)
	if r.clock.pending() != 1 {
		t.Fatalf("armed timers = %d, want 1 for the late ask", r.clock.pending())
	}
	r.clock.Advance(10 * time.Second)
	r.wantBody(t, "3 approvals waiting")
	r.noLockViolation(t)
}

// AN-4.S1-S5: only approvals still open count, and resolve is forgiving.
func TestToastCountsOnlyOpenApprovals(t *testing.T) {
	t.Run("resolved before the deferred toast fires sends nothing", func(t *testing.T) {
		r := newNotifyRig(t)
		r.ask("a")
		r.wantBody(t, oneText)
		r.ask("b")
		r.resolve("a", "b")
		r.clock.Advance(10 * time.Second)
		r.noToast(t)
	})
	t.Run("3 asked 1 resolved", func(t *testing.T) {
		r := newNotifyRig(t)
		r.ask("a")
		r.wantBody(t, oneText)
		r.ask("b", "c")
		r.resolve("a")
		r.clock.Advance(10 * time.Second)
		r.wantBody(t, twoText)
	})
	t.Run("unknown resolve is ignored and the count stays non-negative", func(t *testing.T) {
		r := newNotifyRig(t)
		r.resolve("ghost", "ghost")
		r.ask("a")
		r.wantBody(t, oneText)
	})
	t.Run("a duplicate ask counts once", func(t *testing.T) {
		r := newNotifyRig(t)
		r.ask("a", "a")
		r.wantBody(t, oneText)
		r.ask("a")
		r.clock.Advance(10 * time.Second)
		r.noToast(t)
	})
	t.Run("after all resolved a new ask is a single", func(t *testing.T) {
		r := newNotifyRig(t)
		r.ask("a")
		r.wantBody(t, oneText)
		r.resolve("a")
		r.clock.Advance(10 * time.Second)
		r.ask("b")
		r.wantBody(t, oneText)
	})
}

// AN-3.S6: the drain stops the policy; nothing more is sent and no timer stays.
func TestDrainStopsToasts(t *testing.T) {
	r := newNotifyRig(t)
	r.start(t)
	r.ask("a", "b")
	r.wantBody(t, oneText)
	if r.clock.pending() != 1 {
		t.Fatalf("pending timers = %d, want 1", r.clock.pending())
	}
	r.s.OnTrayQuit()
	if r.clock.pending() != 0 {
		t.Error("the drain left a timer armed")
	}
	r.clock.Advance(time.Minute)
	r.ask("c")
	r.clock.Advance(time.Minute)
	r.noToast(t)
	close(r.release)
	r.wait(t)
}

// AN-6.S4: a failed send is logged without the text and the next ask still works.
func TestToastSendFailureIsLoggedAndNotFatal(t *testing.T) {
	r := newNotifyRig(t)
	r.n.err = errors.New("com refused")
	r.ask("a")
	r.waitToast(t)
	if got := r.logText(); got != "toast failed" {
		t.Errorf("log = %q, want the fixed message only", got)
	}
	r.n.err = nil
	r.clock.Advance(10 * time.Second)
	r.ask("b")
	r.wantBody(t, twoText)
}

// DT-5.S6: the first-hide notice neither waits for nor spends the approval budget.
func TestFirstHideNoticeIgnoresApprovalRateLimit(t *testing.T) {
	t.Run("notice sent while the approval limit is exhausted", func(t *testing.T) {
		r := newNotifyRig(t)
		r.start(t)
		r.ask("a")
		r.wantBody(t, oneText)
		r.ask("b") // deferred
		r.s.OnClose()
		if tt := r.waitToast(t); tt.Body != FirstHideText || tt.ID != NoticeToastID {
			t.Errorf("toast = %+v, want the first-hide notice", tt)
		}
		r.clock.Advance(10 * time.Second)
		r.wantBody(t, twoText)
		r.finish(t)
	})
	t.Run("notice does not delay the first approval toast", func(t *testing.T) {
		r := newNotifyRig(t)
		r.start(t)
		r.s.OnClose()
		r.waitToast(t)
		r.ask("a")
		r.wantBody(t, oneText)
		r.finish(t)
	})
}

// AN-5, NC-2.S7: a click shows, restores, focuses and opens the approvals route
// from the ready base alone; the pairing code never reaches it.
func TestToastClick(t *testing.T) {
	t.Run("hidden window navigates to the approvals route", func(t *testing.T) {
		var o nodeapp.Options
		s := fakeShell(&o, 0)
		w := &fakeWindow{}
		s.Serve(t.Context(), w)
		before := len(w.log())
		s.hidden = true
		s.OnToastClick()
		got := strings.Join(w.log()[before:], "|")
		want := "show|restore|focus|url:http://127.0.0.1:7878/#/approvals"
		if got != want {
			t.Errorf("calls = %q, want %q", got, want)
		}
		if strings.Contains(got, secretCode) {
			t.Error("the pairing code reached the click navigation")
		}
	})
	t.Run("draining keeps the closing view", func(t *testing.T) {
		r := newNotifyRig(t)
		r.start(t)
		r.s.base = "http://127.0.0.1:7878"
		r.s.OnTrayQuit()
		r.s.OnToastClick()
		if strings.Contains(calls(r.w), "#/approvals") {
			t.Errorf("navigated while draining: %s", calls(r.w))
		}
		close(r.release)
		r.wait(t)
	})
	t.Run("before the Node is ready only the window is brought back", func(t *testing.T) {
		r := newNotifyRig(t)
		r.s.OnToastClick()
		if got := calls(r.w); got != "restore|focus" || strings.Contains(got, "url:") {
			t.Errorf("calls = %q", got)
		}
	})
	t.Run("no window and no notifier never panic", func(t *testing.T) {
		s := New()
		s.OnToastClick()
		s.OnApprovalAsked("s", "p")
		s.OnApprovalResolved("s", "p")
	})
}

// AN-6: Serve hands the Node the approval hooks, and they reach the policy.
func TestServeWiresTheNodeApprovalHooksToThePolicy(t *testing.T) {
	s := New()
	s.Probe = func(string) error { return nil }
	n := newFakeNotifier()
	s.SetNotifier(n)
	var wired bool
	s.Run = func(_ context.Context, o nodeapp.Options) int {
		if o.OnApprovalAsked == nil || o.OnApprovalResolved == nil {
			return 1
		}
		wired = true
		o.OnApprovalAsked("session-1", "perm-1")
		o.OnApprovalResolved("session-1", "perm-1")
		return 0
	}
	s.Serve(t.Context(), &fakeWindow{})
	if !wired {
		t.Fatal("Serve must set both approval hooks on the Node options")
	}
	select {
	case tt := <-n.sent:
		if tt.ID != ApprovalsToastID {
			t.Errorf("toast = %+v", tt)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the asked hook never reached the policy")
	}
}
