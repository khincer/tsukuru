package push

import (
	"slices"
	"testing"
	"time"
)

type fakeClock struct {
	now    time.Time
	timers []*fakeTimer
}

type fakeTimer struct {
	at      time.Time
	f       func()
	stopped bool
}

func newFakeClock() *fakeClock      { return &fakeClock{now: time.Unix(1_000_000, 0)} }
func (c *fakeClock) Now() time.Time { return c.now }
func (c *fakeClock) AfterFunc(d time.Duration, f func()) func() bool {
	t := &fakeTimer{at: c.now.Add(d), f: f}
	c.timers = append(c.timers, t)
	return func() bool { was := !t.stopped; t.stopped = true; return was }
}

// advance fires every timer that falls due, in order, at its own instant.
func (c *fakeClock) advance(d time.Duration) {
	target := c.now.Add(d)
	for {
		var next *fakeTimer
		for _, t := range c.timers {
			if !t.stopped && !t.at.After(target) && (next == nil || t.at.Before(next.at)) {
				next = t
			}
		}
		if next == nil {
			c.now = target
			return
		}
		next.stopped = true
		if next.at.After(c.now) {
			c.now = next.at
		}
		next.f()
	}
}

type sink struct {
	bodies []string
	spend  bool // Deliver result; false models "no recipients"
}

func (s *sink) deliver(body string) bool { s.bodies = append(s.bodies, body); return s.spend }

func newPolicy(spend bool) (*Policy, *fakeClock, *sink) {
	c, s := newFakeClock(), &sink{spend: spend}
	return &Policy{Clock: c, Deliver: s.deliver}, c, s
}

func wantBodies(t *testing.T, s *sink, want ...string) {
	t.Helper()
	if got := s.bodies; !slices.Equal(got, want) {
		t.Fatalf("deliveries %q, want %q", got, want)
	}
}

const one, many = "An agent is waiting for your approval", " approvals waiting"

func TestPolicyFirstAskSendsFixedText(t *testing.T) {
	p, _, s := newPolicy(true)
	p.Asked("s1", "p1")
	p.Asked("s1", "p1") // a repeat of an open id changes nothing
	wantBodies(t, s, one)
}

func TestPolicyCoalescesAsksInsideTheGap(t *testing.T) {
	p, c, s := newPolicy(true)
	p.Asked("s", "a")
	p.Asked("s", "b")
	p.Asked("s", "c")
	p.Asked("s", "d")
	wantBodies(t, s, one) // nothing inside the gap
	c.advance(ToastGap - time.Second)
	wantBodies(t, s, one)
	c.advance(time.Second)
	wantBodies(t, s, one, "4"+many) // one deferred send with the pending count
	c.advance(10 * ToastGap)
	wantBodies(t, s, one, "4"+many)
}

func TestPolicyResolvedBeforeTheTimerSendsNothing(t *testing.T) {
	p, c, s := newPolicy(true)
	p.Asked("s", "a")
	p.Asked("s", "b")
	p.Resolved("s", "b")
	p.Resolved("s", "unknown") // ignored
	p.Resolved("s", "a")
	c.advance(ToastGap)
	wantBodies(t, s, one) // open set empty at fire time: no second send

	p.Asked("s", "c") // gap passed: sends at once, singular text again
	wantBodies(t, s, one, one)
}

func TestPolicyNoRecipientsDoesNotSpendTheGap(t *testing.T) {
	p, _, s := newPolicy(false)
	p.Asked("s", "a")
	p.Asked("s", "b") // still no gap spent: delivered immediately, not deferred
	wantBodies(t, s, one, "2"+many)
}

func TestPolicyStopSilencesAsksAndTimers(t *testing.T) {
	p, c, s := newPolicy(true)
	p.Asked("s", "a")
	p.Asked("s", "b") // armed
	p.Stop()
	c.advance(ToastGap)
	p.Asked("s", "c")
	wantBodies(t, s, one)
}
