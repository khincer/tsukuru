package shell

import (
	"strconv"
	"strings"
	"sync"
	"time"
)

// The closed text of the approvals toast. The count is the only variable part.
const (
	ApprovalsToastID = "tsukuru-approvals"
	oneApprovalText  = "An agent is waiting for your approval"
	// ToastGap is the least time between two approvals toasts.
	ToastGap = 10 * time.Second
)

// Clock is the time source of the toast policy; tests replace it.
type Clock interface {
	Now() time.Time
	// AfterFunc runs f once after d and returns a function that stops it.
	AfterFunc(d time.Duration, f func()) (stop func() bool)
}

type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }
func (realClock) AfterFunc(d time.Duration, f func()) func() bool {
	return time.AfterFunc(d, f).Stop
}

// approvals is the toast policy: which approvals are open, and when to tell the
// user. The zero value is ready. It never holds mu or sendMu while it calls the
// window, the notifier or the shell (D9).
type approvals struct {
	mu       sync.Mutex
	open     map[string]struct{}
	lastSent time.Time
	sent     bool
	stopTmr  func() bool // non-nil while one deferred toast is armed
	stopped  bool
	sendMu   sync.Mutex // serialises decide-and-send
}

func (s *Shell) clock() Clock {
	if s.Clock != nil {
		return s.Clock
	}
	return realClock{}
}

// OnApprovalAsked records a live approval and sends or defers a toast. A repeat
// of an id already open changes nothing.
func (s *Shell) OnApprovalAsked(_, permissionID string) {
	a := &s.apv
	a.mu.Lock()
	if a.stopped {
		a.mu.Unlock()
		return
	}
	if _, dup := a.open[permissionID]; dup {
		a.mu.Unlock()
		return
	}
	if a.open == nil {
		a.open = map[string]struct{}{}
	}
	a.open[permissionID] = struct{}{}
	if a.stopTmr != nil { // a deferred toast already covers this ask
		a.mu.Unlock()
		return
	}
	clk := s.clock()
	if wait := a.lastSent.Add(ToastGap).Sub(clk.Now()); a.sent && wait > 0 {
		a.stopTmr = clk.AfterFunc(wait, s.deferred)
		a.mu.Unlock()
		return
	}
	a.mu.Unlock()
	s.deliver()
}

// OnApprovalResolved forgets an approval. An unknown id is ignored.
func (s *Shell) OnApprovalResolved(_, permissionID string) {
	s.apv.mu.Lock()
	delete(s.apv.open, permissionID)
	s.apv.mu.Unlock()
}

func (s *Shell) deferred() {
	s.apv.mu.Lock()
	s.apv.stopTmr = nil
	s.apv.mu.Unlock()
	s.deliver()
}

// stopToasts ends the policy for good: no later ask or timer sends anything.
func (s *Shell) stopToasts() {
	a := &s.apv
	a.mu.Lock()
	a.stopped = true
	stop := a.stopTmr
	a.stopTmr = nil
	a.mu.Unlock()
	if stop != nil {
		stop()
	}
}

// deliver sends one toast for the approvals open now, unless none are open, the
// policy stopped, or the user is looking at the window. A skipped toast does not
// spend the rate limit. The gap is checked again here: an ask that decided to
// send while a deferred toast was going out waits for the next window instead.
func (s *Shell) deliver() {
	a := &s.apv
	a.sendMu.Lock()
	defer a.sendMu.Unlock()

	clk := s.clock()
	a.mu.Lock()
	if wait := a.lastSent.Add(ToastGap).Sub(clk.Now()); a.sent && wait > 0 && !a.stopped {
		if a.stopTmr == nil {
			a.stopTmr = clk.AfterFunc(wait, s.deferred)
		}
		a.mu.Unlock()
		return
	}
	n, stopped := len(a.open), a.stopped
	a.mu.Unlock()

	s.mu.Lock()
	win, notifier := s.win, s.notifier
	s.mu.Unlock()

	if n == 0 || stopped || notifier == nil {
		return
	}
	if win != nil && win.Visible() && win.Focused() && !win.Minimised() {
		return
	}
	body := oneApprovalText
	if n > 1 {
		body = strconv.Itoa(n) + " approvals waiting"
	}
	a.mu.Lock()
	a.lastSent, a.sent = s.clock().Now(), true // an error spends it too
	a.mu.Unlock()
	if notifier.Send(Toast{ID: ApprovalsToastID, Title: ToastTitle, Body: body}) != nil {
		s.logf("toast failed")
	}
}

// OnToastClick runs when the user activates a toast. It brings the window back
// and opens the approvals route from the Node's base URL alone, so the pairing
// code never enters the URL. While the Node drains the closing view is kept.
func (s *Shell) OnToastClick() {
	s.mu.Lock()
	win, base, closing := s.win, s.base, s.closing
	s.mu.Unlock()
	s.ShowWindow()
	if win != nil && base != "" && !closing {
		win.SetURL(strings.TrimRight(base, "/") + "/#/approvals")
	}
}
