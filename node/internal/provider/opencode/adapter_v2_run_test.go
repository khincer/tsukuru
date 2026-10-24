package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tsukuru/node/internal/provider"
	"tsukuru/node/internal/provider/opencode/ocstub"
)

// runScript answers lastRun from a script: the n-th read of a session gets its n-th outcome
// (the last one repeats), or err when set. It counts the reads.
type runScript struct {
	backend
	mu     sync.Mutex
	reads  map[string]int
	script map[string][]runOutcome
	err    error
}

func (r *runScript) lastRun(_ context.Context, sid string) (runOutcome, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := r.reads[sid]
	r.reads[sid]++
	if r.err != nil {
		return runOutcome{}, r.err
	}
	s := r.script[sid]
	if len(s) == 0 {
		return runOutcome{}, nil
	}
	return s[min(n, len(s)-1)], nil
}

func (r *runScript) count(sid string) int { r.mu.Lock(); defer r.mu.Unlock(); return r.reads[sid] }

// runAdapter is a run-tracking adapter on stub whose lastRun follows script and whose re-read
// waits are recorded instead of slept.
func runAdapter(t *testing.T, stub *ocstub.V2, script map[string][]runOutcome, err error) (*Adapter, *runScript, *[]time.Duration) {
	t.Helper()
	rs := &runScript{reads: map[string]int{}, script: script, err: err}
	a := v2Adapter(t, stub, func(b backend) backend { rs.backend = b; return rs })
	a.runs = true
	var waits []time.Duration
	a.sleep = func(_ context.Context, d time.Duration) error { waits = append(waits, d); return nil }
	return a, rs, &waits
}

var failedRun = func(id string) runOutcome { return runOutcome{ID: id, Err: boom} }

func TestV2IdleOnSecondRead(t *testing.T) {
	for _, tc := range []struct {
		name   string
		script []runOutcome
		reads  int
		waits  []time.Duration
	}{
		{"second read", []runOutcome{{}, failedRun("m2")}, 2, []time.Duration{100 * time.Millisecond}},
		{"third read", []runOutcome{{}, {}, failedRun("m2")}, 3, []time.Duration{100 * time.Millisecond, 250 * time.Millisecond}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, rs, waits := runAdapter(t, ocstub.NewV2(""), map[string][]runOutcome{"s1": tc.script}, nil)
			tr := newTracker()
			run(tr, stat("s1", "busy"))
			evs, err := a.resync(bg, tr, false)
			if err != nil {
				t.Fatal(err)
			}
			if got, want := render(evs), []string{"session.error|s1|", "session.status|s1|"}; !reflect.DeepEqual(got, want) {
				t.Fatalf("got %q, want %q: the late idle message's error must be used", got, want)
			}
			if rs.count("s1") != tc.reads || !reflect.DeepEqual(*waits, tc.waits) {
				t.Fatalf("reads = %d waits = %v, want %d and %v", rs.count("s1"), *waits, tc.reads, tc.waits)
			}
			if tr.ends["s1"] != "m2" {
				t.Errorf("ends = %v, want m2", tr.ends)
			}
		})
	}
}

func TestV2IdleNeverAppearsEndsNoOutcome(t *testing.T) {
	a, rs, waits := runAdapter(t, ocstub.NewV2(""), map[string][]runOutcome{"s1": {{}}}, nil)
	tr := newTracker()
	run(tr, stat("s1", "busy"))
	tr.ends["s1"] = "m1"
	evs, err := a.resync(bg, tr, false)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := render(evs), []string{"session.status|s1|"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q, want an idle with no error", got)
	}
	if rs.count("s1") != 3 || !reflect.DeepEqual(*waits, []time.Duration{100 * time.Millisecond, 250 * time.Millisecond}) {
		t.Fatalf("reads = %d waits = %v, want 3 reads after 100ms and 250ms", rs.count("s1"), *waits)
	}
	if tr.ends["s1"] != "m1" || len(tr.busy) != 0 {
		t.Errorf("ends = %v busy = %v, want ends untouched and idle", tr.ends, tr.busy)
	}
}

// A busy session whose newest message is still the previous run's idle message has not ended
// yet: the old outcome must neither be read as this run's nor raise a stale error.
func TestV2StaleIdleOfPreviousRunNotAnOutcome(t *testing.T) {
	a, rs, _ := runAdapter(t, ocstub.NewV2(""), map[string][]runOutcome{"s1": {failedRun("m1")}}, nil)
	tr := newTracker()
	run(tr, stat("s1", "busy"))
	tr.ends["s1"] = "m1"
	evs, err := a.resync(bg, tr, false)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := render(evs), []string{"session.status|s1|"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q, want an idle without the previous run's error", got)
	}
	if rs.count("s1") != 3 {
		t.Fatalf("reads = %d, want 3", rs.count("s1"))
	}
}

func TestV2UnknownSessionOldIdleNoEvents(t *testing.T) {
	a, rs, waits := runAdapter(t, ocstub.NewV2(""), map[string][]runOutcome{"s1": {failedRun("m1")}}, nil)
	tr := newTracker()
	tr.touched["s1"] = true
	evs, err := a.resync(bg, tr, false)
	if err != nil || len(evs) != 0 {
		t.Fatalf("got %v %v, want nothing for a session first seen with an old idle message", render(evs), err)
	}
	if tr.ends["s1"] != "m1" || rs.count("s1") != 1 || len(*waits) != 0 {
		t.Fatalf("ends = %v reads = %d waits = %v, want seeded after one read", tr.ends, rs.count("s1"), *waits)
	}
	if len(tr.touched) != 0 {
		t.Errorf("touched = %v after a successful resync, want empty", tr.touched)
	}
}

func TestV2TouchedKnownSessionNewRunEmitsOnce(t *testing.T) {
	a, _, _ := runAdapter(t, ocstub.NewV2(""), map[string][]runOutcome{"s1": {failedRun("m2")}}, nil)
	tr := newTracker()
	tr.ends["s1"] = "m1"
	tr.touched["s1"] = true
	evs, err := a.resync(bg, tr, false)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := render(evs), []string{"session.status|s1|", "session.error|s1|", "session.status|s1|"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q, want busy, error, idle", got)
	}
	if again, _ := a.resync(bg, tr, false); len(again) != 0 {
		t.Fatalf("the same run emitted again: %v", render(again))
	}
}

func TestV2LastRun404PrunesEnds(t *testing.T) {
	stub := ocstub.NewV2("") // knows no session: the message read answers 404 SessionNotFoundError
	a, _, _ := runAdapter(t, stub, nil, nil)
	a.be = v2{a.c}
	tr := newTracker()
	tr.ends["s1"] = "m1"
	tr.touched["s1"] = true
	evs, err := a.resync(bg, tr, false)
	if err != nil || len(evs) != 0 {
		t.Fatalf("got %v %v, want a clean resync", render(evs), err)
	}
	if len(tr.ends) != 0 {
		t.Fatalf("ends = %v, want the gone session pruned", tr.ends)
	}
}

func TestV2LastRunOtherErrorAbortsResync(t *testing.T) {
	a, _, _ := runAdapter(t, ocstub.NewV2(""), nil, errors.New("read failed"))
	tr := newTracker()
	run(tr, stat("s1", "busy"))
	tr.ends["s1"] = "m1"
	tr.touched["s1"] = true
	evs, err := a.resync(bg, tr, false)
	if err == nil || len(evs) != 0 {
		t.Fatalf("got %v %v, want the resync to fail", render(evs), err)
	}
	if !tr.busy["s1"] || tr.ends["s1"] != "m1" || !tr.touched["s1"] {
		t.Fatalf("busy = %v ends = %v touched = %v, want the tracker untouched", tr.busy, tr.ends, tr.touched)
	}
}

// Active lists a permission-blocked session as running (live check): it is busy, not a
// candidate, and its message list is never read.
func TestV2PermissionBlockedSessionNotCandidate(t *testing.T) {
	stub := ocstub.NewV2("")
	stub.Ask("s1", "p1")
	a, rs, _ := runAdapter(t, stub, nil, nil)
	tr := newTracker()
	run(tr, stat("s1", "busy"))
	tr.touched["s1"] = true
	if _, err := a.resync(bg, tr, false); err != nil {
		t.Fatal(err)
	}
	if rs.count("s1") != 0 {
		t.Fatalf("lastRun read %d times for an active session", rs.count("s1"))
	}
}

// Pending permissions name candidate sessions too.
func TestV2PendingSessionIsCandidate(t *testing.T) {
	a, rs, _ := runAdapter(t, ocstub.NewV2(""), map[string][]runOutcome{"s1": {{ID: "m1"}}}, nil)
	tr := newTracker()
	tr.pending["p1"] = "s1"
	if _, err := a.resync(bg, tr, false); err != nil {
		t.Fatal(err)
	}
	if rs.count("s1") != 1 {
		t.Fatalf("lastRun reads = %d, want 1", rs.count("s1"))
	}
}

// v1 passes nil ran and gone: touched sessions are never read and ends stays empty.
func TestV1PassesNilRanGone(t *testing.T) {
	stub := ocstub.New("")
	t.Cleanup(stub.Close)
	a, err := New(NewConfig(stub.URL(), ""))
	if err != nil {
		t.Fatal(err)
	}
	rs := &runScript{backend: a.be, reads: map[string]int{}}
	a.be = rs
	tr := newTracker()
	tr.touched["s2"] = true
	tr.busy["s1"] = true
	evs, err := a.resync(bg, tr, false)
	if err != nil {
		t.Fatal(err)
	}
	if got := render(evs); !reflect.DeepEqual(got, []string{"session.status|s1|"}) {
		t.Fatalf("got %q, want only s1's idle", got)
	}
	if len(tr.ends) != 0 {
		t.Fatalf("ends = %v, want empty", tr.ends)
	}
	if rs.count("s2") != 0 || rs.count("s1") != 1 {
		t.Fatalf("lastRun reads s1 = %d s2 = %d, want 1 and 0", rs.count("s1"), rs.count("s2"))
	}
}

// drain collects the events already queued or arriving within the settle window.
func drain(ch <-chan provider.Event) (out []provider.Event) {
	for {
		select {
		case ev := <-ch:
			out = append(out, ev)
		case <-time.After(300 * time.Millisecond):
			return
		}
	}
}

func types(evs []provider.Event) (out []string) {
	for _, ev := range evs {
		t := ev.Type
		if ev.Type == provider.SessionStatus {
			var p struct{ Status struct{ Type string } }
			json.Unmarshal(ev.Raw, &p)
			t += ":" + p.Status.Type
		}
		out = append(out, t)
	}
	return
}

// A run that starts and ends inside one coalesced burst: busy (live), then the REST outcome's
// error if any, then idle, each once.
func TestV2RunInsideOneBurstFailed(t *testing.T) {
	stub, ch := connectedV2(t, func(*Adapter) {})
	stub.AddSession("s1")
	stub.Finish("s1", "failed", "boom")
	stub.Emit(started("s1") + ocstub.Frame("session.execution.failed", map[string]string{"sessionID": "s1"}))
	evs := drain(ch)
	if got, want := types(evs), []string{"session.status:busy", "session.error", "session.status:idle"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
	if !strings.Contains(string(evs[1].Raw), "boom") {
		t.Errorf("error raw %s lacks the failure", evs[1].Raw)
	}
}

func TestV2RunInsideOneBurstSucceeded(t *testing.T) {
	stub, ch := connectedV2(t, func(*Adapter) {})
	stub.AddSession("s1")
	stub.Finish("s1", "succeeded", "")
	stub.Emit(started("s1") + succeeded("s1"))
	if got, want := types(drain(ch)), []string{"session.status:busy", "session.status:idle"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// The resync after a live started must not emit a second busy for the same run.
func TestV2ResyncAfterLiveStartedNoSecondBusy(t *testing.T) {
	stub, ch := connectedV2(t, func(*Adapter) {})
	stub.AddSession("s1")
	stub.Activate("s1")
	stub.Emit(started("s1"))
	evs := drain(ch)
	if got, want := types(evs), []string{"session.status:busy"}; !reflect.DeepEqual(got, want) || synthetic(evs[0]) {
		t.Fatalf("got %q, want one live busy", got)
	}
	if hits(stub, resyncReq) < 2 {
		t.Fatalf("resyncs = %d, want the burst resync to have run", hits(stub, resyncReq))
	}
}

// A run that ended while the stream was not watching it (no started frame at all): a later
// frame for the session finds a new idle message and reports busy, error, idle.
func TestV2CompletedRunBetweenResyncsReported(t *testing.T) {
	stub, ch := connectedV2(t, func(*Adapter) {})
	stub.AddSession("s1")
	stub.Emit(succeeded("s1")) // first sighting: seeds the run id silently
	settle()
	if evs := drain(ch); len(evs) != 0 {
		t.Fatalf("seeding emitted %q", types(evs))
	}
	stub.Finish("s1", "failed", "boom") // a run began and ended unseen
	stub.Emit(succeeded("s1"))
	if got, want := types(drain(ch)), []string{"session.status:busy", "session.error", "session.status:idle"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// fakeTimer stands in for the safety timer: fire runs the callback by hand and stops counts.
type fakeTimer struct {
	f     func()
	stops atomic.Int32
}

func (t *fakeTimer) Stop() bool { t.stops.Add(1); return true }

type fakeTimers struct {
	mu   sync.Mutex
	made []*fakeTimer
}

func (r *fakeTimers) hook(f func()) stopper {
	r.mu.Lock()
	defer r.mu.Unlock()
	t := &fakeTimer{f: f}
	r.made = append(r.made, t)
	return t
}

func (r *fakeTimers) count() int { r.mu.Lock(); defer r.mu.Unlock(); return len(r.made) }

func (r *fakeTimers) at(i int) *fakeTimer { r.mu.Lock(); defer r.mu.Unlock(); return r.made[i] }

func withTimers(r *fakeTimers) func(*Adapter) { return func(a *Adapter) { a.safetyTimer = r.hook } }

func TestV2SafetyReconnectWhileBusy(t *testing.T) {
	var timers fakeTimers
	stub := ocstub.NewV2("")
	stub.Ask("s1", "p1") // active at attach: busy
	connectV2(t, stub, withTimers(&timers))
	waitFor(t, "the safety timer to be armed", func() bool { return timers.count() == 1 })
	timers.at(0).f() // five minutes passed
	waitFor(t, "a reconnect", func() bool { return hits(stub, subscribeReq) >= 2 })
	waitFor(t, "its resync", func() bool { return hits(stub, resyncReq) >= 2 })
	waitFor(t, "a new deadline on the new stream", func() bool { return timers.count() == 2 })
}

func TestV2SafetyStoppedWhenBusyEmpty(t *testing.T) {
	var timers fakeTimers
	stub := ocstub.NewV2("")
	stub.Ask("s1", "p1")
	connectV2(t, stub, withTimers(&timers))
	waitFor(t, "armed", func() bool { return timers.count() == 1 })
	stub.Interrupt("s1") // busy empties through the resync it triggers
	waitFor(t, "the timer to be stopped", func() bool { return timers.at(0).stops.Load() == 1 })
	settle()
	if timers.count() != 1 {
		t.Fatalf("%d timers made, want no re-arm while nothing is busy", timers.count())
	}
}

// A session that goes busy again after the timer was stopped gets a new deadline on the same
// stream: a stopped timer is dropped, not kept.
func TestV2SafetyReArmedAfterStop(t *testing.T) {
	var timers fakeTimers
	stub := ocstub.NewV2("")
	stub.Ask("s1", "p1")
	connectV2(t, stub, withTimers(&timers))
	waitFor(t, "armed", func() bool { return timers.count() == 1 })
	stub.Interrupt("s1")
	waitFor(t, "the timer to be stopped", func() bool { return timers.at(0).stops.Load() == 1 })
	stub.Emit(started("s1")) // busy again, from a live frame
	waitFor(t, "a second timer", func() bool { return timers.count() == 2 })
	if got := hits(stub, subscribeReq); got != 1 {
		t.Fatalf("subscriptions = %d, want the re-arm on the same stream", got)
	}
}

func TestV2SafetyNeverArmedWithoutBusy(t *testing.T) {
	var timers fakeTimers
	stub, _ := connectedV2(t, withTimers(&timers))
	stub.Emit(succeeded("s1"))
	settle()
	if timers.count() != 0 {
		t.Fatalf("%d timers made with nothing busy", timers.count())
	}
}

// Both a busy that comes from a frame and one that comes from a resync arm the timer, once:
// later frames do not move the deadline.
func TestV2SafetyArmedAfterEveryFrameAndResync(t *testing.T) {
	t.Run("resync", func(t *testing.T) {
		var timers fakeTimers
		stub, _ := connectedV2(t, withTimers(&timers))
		stub.AddSession("s1")
		stub.Activate("s1")
		stub.Emit(succeeded("s1")) // no busy of its own: the resync finds s1 active
		waitFor(t, "armed by the resync", func() bool { return timers.count() == 1 })
	})
	// The frame that makes a session busy arms the timer itself, before the resync it asks for.
	t.Run("frame", func(t *testing.T) {
		var timers fakeTimers
		var stubp atomic.Pointer[ocstub.V2]
		var resyncsWhenArmed atomic.Int32
		stub, _ := connectedV2(t, func(a *Adapter) {
			a.safetyTimer = func(f func()) stopper {
				resyncsWhenArmed.Store(int32(hits(stubp.Load(), resyncReq)))
				return timers.hook(f)
			}
		})
		stubp.Store(stub)
		stub.AddSession("s1")
		stub.Activate("s1")
		stub.Emit(started("s1"))
		waitFor(t, "armed", func() bool { return timers.count() == 1 })
		if got := resyncsWhenArmed.Load(); got != 1 {
			t.Fatalf("%d resyncs had run when the timer was armed, want only the attach: the frame arms it", got)
		}
	})
	t.Run("deadline is not reset by frames", func(t *testing.T) {
		var timers fakeTimers
		stub, _ := connectedV2(t, withTimers(&timers))
		stub.AddSession("s1")
		stub.Activate("s1")
		stub.Emit(started("s1"))
		waitFor(t, "armed", func() bool { return timers.count() == 1 })
		for i := range 3 {
			stub.Emit(started("s1") + ocstub.Frame("session.text.delta", map[string]string{"sessionID": "s1"}))
			waitFor(t, "the resync", func() bool { return hits(stub, resyncReq) >= 3+i })
		}
		if timers.count() != 1 || timers.at(0).stops.Load() != 0 {
			t.Fatalf("timers = %d stops = %d, want the one deadline untouched", timers.count(), timers.at(0).stops.Load())
		}
	})
}

// A stream that ends for any reason stops its timer (here a failed resync), so a stale
// deadline cannot cancel the next stream.
func TestV2SafetyTimerStoppedOnServeExit(t *testing.T) {
	var timers fakeTimers
	stub := ocstub.NewV2("")
	stub.Ask("s1", "p1")
	connectV2(t, stub, withTimers(&timers))
	waitFor(t, "armed", func() bool { return timers.count() == 1 })
	stub.FailActive(500)
	stub.Emit(succeeded("s1"))
	waitFor(t, "the old timer to be stopped", func() bool { return timers.at(0).stops.Load() == 1 })
}

func TestSafetyV2IsFiveMinutes(t *testing.T) {
	if safetyV2 != 5*time.Minute {
		t.Fatalf("safetyV2 = %v", safetyV2)
	}
}

// A session still busy after the diff has not finished: its run id is not recorded.
func TestTrackerResyncStillBusyRunIgnored(t *testing.T) {
	tr := newTracker()
	tr.ends["s1"] = "m1"
	evs := tr.resync(nil, map[string]struct{ Type string }{"s1": {"busy"}}, nil, map[string]string{"s1": "m2"}, nil)
	if got := render(evs); !reflect.DeepEqual(got, []string{"session.status|s1|"}) || tr.ends["s1"] != "m1" {
		t.Fatalf("got %q ends %v, want only the busy and ends untouched", got, tr.ends)
	}
}

// A known session whose idle message has not landed yet is read again, busy or not.
func TestV2KnownSessionIdleOnSecondRead(t *testing.T) {
	a, rs, waits := runAdapter(t, ocstub.NewV2(""), map[string][]runOutcome{"s1": {{}, failedRun("m2")}}, nil)
	tr := newTracker()
	tr.ends["s1"] = "m1"
	tr.touched["s1"] = true
	evs, err := a.resync(bg, tr, false)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := render(evs), []string{"session.status|s1|", "session.error|s1|", "session.status|s1|"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
	if rs.count("s1") != 2 || len(*waits) != 1 {
		t.Fatalf("reads = %d waits = %v", rs.count("s1"), *waits)
	}
}

// A trigger frame that names no session adds no candidate (an empty id would be read as a path).
func TestV2TriggerWithoutSessionIDNoCandidate(t *testing.T) {
	stub, _ := connectedV2(t, func(*Adapter) {})
	stub.Emit(ocstub.Frame("session.execution.succeeded", map[string]string{}))
	waitFor(t, "the resync", func() bool { return hits(stub, resyncReq) >= 2 })
	settle()
	if hits(stub, subscribeReq) != 1 {
		t.Fatalf("subscriptions = %d, want the resync to succeed without a reconnect", hits(stub, subscribeReq))
	}
}

// The safety reconnect belongs to run-tracking backends only.
func TestV1SafetyNeverArmed(t *testing.T) {
	var timers fakeTimers
	stub := ocstub.New("")
	t.Cleanup(stub.Close)
	stub.Ask("s1", "p1") // busy at attach
	a, err := New(NewConfig(stub.URL(), ""))
	if err != nil {
		t.Fatal(err)
	}
	a.safetyTimer = timers.hook
	ctx, cancel := context.WithCancel(bg)
	t.Cleanup(cancel)
	ch, err := a.Connect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	recv(t, ch)
	settle()
	if timers.count() != 0 {
		t.Fatalf("%d safety timers for a v1 stream", timers.count())
	}
}

func TestWaitHonoursContext(t *testing.T) {
	a := &Adapter{}
	if err := a.wait(bg, time.Millisecond); err != nil {
		t.Fatalf("wait = %v", err)
	}
	ctx, cancel := context.WithCancel(bg)
	cancel()
	if err := a.wait(ctx, time.Hour); !errors.Is(err, context.Canceled) {
		t.Fatalf("wait on a done context = %v", err)
	}
}
