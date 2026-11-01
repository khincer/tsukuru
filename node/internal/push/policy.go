package push

import (
	"strconv"
	"sync"
	"time"
)

// The closed text of the approvals push, the same as the desktop toast. The count is the only
// variable part; nothing derived from an approval ever enters it.
const (
	oneApprovalText = "An agent is waiting for your approval"
	// ToastGap is the least time between two approvals pushes.
	ToastGap = 10 * time.Second
)

// Clock is the time source of the policy; tests replace it.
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

// Policy is the coalescing rule for approval pushes, a port of the desktop toast policy: which
// approvals are open, and when to tell the phone. It has no notion of window focus. The zero
// value is ready once Deliver is set. It never holds a lock while it calls Deliver.
type Policy struct {
	Clock Clock
	// Deliver sends one notification with body and reports whether it went out. False (no
	// device to address) does not spend the gap.
	Deliver func(body string) bool

	mu       sync.Mutex
	open     map[string]struct{}
	lastSent time.Time
	sent     bool
	stopTmr  func() bool // non-nil while one deferred push is armed
	stopped  bool
	sendMu   sync.Mutex // serialises decide-and-send
}

func (p *Policy) clock() Clock {
	if p.Clock != nil {
		return p.Clock
	}
	return realClock{}
}

// Asked records a live approval and sends or defers a push. A repeat of an open id changes
// nothing.
func (p *Policy) Asked(_, permissionID string) {
	p.mu.Lock()
	if _, dup := p.open[permissionID]; dup || p.stopped {
		p.mu.Unlock()
		return
	}
	if p.open == nil {
		p.open = map[string]struct{}{}
	}
	p.open[permissionID] = struct{}{}
	covered := p.stopTmr != nil // a deferred push already covers this ask
	p.mu.Unlock()
	if !covered {
		p.deliver()
	}
}

// Resolved forgets an approval. An unknown id is ignored.
func (p *Policy) Resolved(_, permissionID string) {
	p.mu.Lock()
	delete(p.open, permissionID)
	p.mu.Unlock()
}

// Stop ends the policy for good: no later ask or timer sends anything.
func (p *Policy) Stop() {
	p.mu.Lock()
	p.stopped = true
	stop := p.stopTmr
	p.stopTmr = nil
	p.mu.Unlock()
	if stop != nil {
		stop()
	}
}

func (p *Policy) deferred() {
	p.mu.Lock()
	p.stopTmr = nil
	p.mu.Unlock()
	p.deliver()
}

// deliver sends one push for the approvals open now, unless none are open or the policy
// stopped. Inside the gap it arms the one deferred timer instead.
func (p *Policy) deliver() {
	p.sendMu.Lock()
	defer p.sendMu.Unlock()

	clk := p.clock()
	p.mu.Lock()
	if p.stopped {
		p.mu.Unlock()
		return
	}
	if wait := p.lastSent.Add(ToastGap).Sub(clk.Now()); p.sent && wait > 0 {
		if p.stopTmr == nil {
			p.stopTmr = clk.AfterFunc(wait, p.deferred)
		}
		p.mu.Unlock()
		return
	}
	n := len(p.open)
	p.mu.Unlock()
	if n == 0 || p.Deliver == nil {
		return
	}
	body := oneApprovalText
	if n > 1 {
		body = strconv.Itoa(n) + " approvals waiting"
	}
	if p.Deliver(body) {
		p.mu.Lock()
		p.lastSent, p.sent = clk.Now(), true
		p.mu.Unlock()
	}
}
