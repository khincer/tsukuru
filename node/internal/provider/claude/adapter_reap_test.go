package claude

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"tsukuru/node/internal/provider/claude/ccstub"
)

// clock is the injected timer source: nothing fires until the test says so.
type clock struct {
	mu sync.Mutex
	ts []*fakeTimer
}

type fakeTimer struct {
	c    *clock
	d    time.Duration
	f    func()
	done bool // stopped or fired
}

func (c *clock) afterFunc(d time.Duration, f func()) stopper {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := &fakeTimer{c: c, d: d, f: f}
	c.ts = append(c.ts, t)
	return t
}

func (t *fakeTimer) Stop() bool {
	t.c.mu.Lock()
	defer t.c.mu.Unlock()
	was := !t.done
	t.done = true
	return was
}

// pending are the timers of duration d that neither fired nor were stopped.
func (c *clock) pending(d time.Duration) []*fakeTimer {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []*fakeTimer
	for _, t := range c.ts {
		if t.d == d && !t.done {
			out = append(out, t)
		}
	}
	return out
}

// fire runs the oldest pending timer of duration d on the caller's goroutine.
func (c *clock) fire(t *testing.T, d time.Duration) {
	t.Helper()
	p := c.pending(d)
	if len(p) == 0 {
		t.Fatalf("no pending timer of %v", d)
	}
	p[0].Stop()
	p[0].f()
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(guard)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("never happened: %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

// stays fails if ch delivers within a short window. A correct implementation
// passes however slow the machine is; the window only gives a wrong one the
// chance to show itself.
func stays[T any](t *testing.T, ch <-chan T, what string) {
	t.Helper()
	select {
	case <-ch:
		t.Fatalf("%s", what)
	case <-time.After(50 * time.Millisecond):
	}
}

func (r *rig) procCount() int {
	r.a.mu.Lock()
	defer r.a.mu.Unlock()
	return len(r.a.procs)
}

// idleCycle runs one prompt to its result, leaving the session idle with its
// reap timer armed.
func (r *rig) idleCycle(sid string) {
	r.t.Helper()
	r.prompt(sid, "x")
	r.fake(sid).push(result("success", false))
	r.expect(sid+busy, sid+idle)
	eventually(r.t, "the idle timer is armed", func() bool { return len(r.clk.pending(defaultIdleReap)) == 1 })
}

func (r *rig) promptAsync(sid, text string) <-chan error {
	done := make(chan error, 1)
	go func() { done <- r.a.SendPrompt(r.ctx, sid, text) }()
	return done
}

func TestIdleReapDefaultsTo300sAndIsConfigurable(t *testing.T) {
	if a := New(Config{}); a.idleReap != 300*time.Second || a.exitGrace != 5*time.Second || a.shutdownGrace != 2*time.Second {
		t.Fatalf("defaults idle %v, exit grace %v, shutdown grace %v", a.idleReap, a.exitGrace, a.shutdownGrace)
	}
	if a := New(Config{IdleReap: 7 * time.Second}); a.idleReap != 7*time.Second {
		t.Fatalf("idle reap = %v, want 7s", a.idleReap)
	}
}

func TestConcurrentSendPromptRespawnCreatesOneChild(t *testing.T) {
	for _, crashed := range []bool{false, true} {
		name, want := "fresh session", 1
		if crashed {
			name, want = "after the child ended", 2
		}
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			if crashed {
				r.prompt(s1, "first")
				r.expect(s1 + busy)
				r.fake(s1).end() // the child leaves on its own
				r.expect(s1+procExited, s1+idle)
			}
			const n = 20
			var wg sync.WaitGroup
			for i := 0; i < n; i++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					if err := r.a.SendPrompt(r.ctx, s1, "x"); err != nil {
						t.Errorf("SendPrompt: %v", err)
					}
				}()
			}
			wg.Wait()
			if r.spawned() != want || r.overlap {
				t.Fatalf("spawned %d (want %d), overlap %v", r.spawned(), want, r.overlap)
			}
			if got := len(r.fake(s1).texts()); got != n {
				t.Fatalf("the live child got %d prompts, want %d", got, n)
			}
		})
	}
}

func TestReapRacingSendPromptNeverTwoLiveChildren(t *testing.T) {
	r := newRig(t)
	r.idleCycle(s1)
	old := r.fake(s1)
	r.clk.fire(t, defaultIdleReap) // the reap begins: stdin closed, the child not gone yet
	if old.closes.Load() != 1 {
		t.Fatalf("closeInput calls = %d, want 1", old.closes.Load())
	}
	done := r.promptAsync(s1, "b")
	stays(t, done, "SendPrompt returned while the reaped child was still running")
	if r.spawned() != 1 {
		t.Fatalf("spawned %d while the reaped child still ran", r.spawned())
	}
	old.end()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("SendPrompt: %v", err)
		}
	case <-time.After(guard):
		t.Fatal("SendPrompt never respawned")
	}
	if r.spawned() != 2 || r.overlap || !slices.Equal(r.fake(s1).texts(), []string{"b"}) {
		t.Fatalf("spawned %d, overlap %v, new child got %q", r.spawned(), r.overlap, r.fake(s1).texts())
	}
	r.expect(s1 + busy)
}

func TestRetiringProcWaitsForExitThenRespawns(t *testing.T) {
	r := newRig(t)
	release := make(chan struct{})
	r.setup = func(n int, f *fakeSess) {
		if n == 1 {
			f.hold = release // its exit is slow: wait() returns only when released
		}
	}
	r.sendFor = func(n int) error { // the first child's pipe is dead: it is retired and replaced
		if n == 1 {
			return errPipeClosed
		}
		return nil
	}
	old := func() *fakeSess { r.mu.Lock(); defer r.mu.Unlock(); return r.all[0] }
	done := r.promptAsync(s1, "x")
	eventually(t, "the dead child was killed", func() bool { r.mu.Lock(); n := len(r.all); r.mu.Unlock(); return n > 0 && old().killed() })
	stays(t, done, "SendPrompt respawned before the retired child was waited for")
	if r.spawned() != 1 {
		t.Fatalf("spawned %d before the old child exited", r.spawned())
	}
	close(release)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("SendPrompt: %v", err)
		}
	case <-time.After(guard):
		t.Fatal("SendPrompt never respawned")
	}
	if r.spawned() != 2 || r.overlap {
		t.Fatalf("spawned %d, overlap %v", r.spawned(), r.overlap)
	}
	r.expect(s1+busy, s1+idle, s1+busy)
}

func TestIdleReapClosesStdinThenKills(t *testing.T) {
	t.Run("a child that ignores the close is killed after the exit grace", func(t *testing.T) {
		r := newRig(t)
		r.idleCycle(s1)
		old := r.fake(s1)
		r.clk.fire(t, defaultIdleReap)
		if old.closes.Load() != 1 || old.killed() {
			t.Fatalf("after the idle timer: closes %d, killed %v; want the stdin closed and no kill yet", old.closes.Load(), old.killed())
		}
		if len(r.clk.pending(exitGrace)) != 1 {
			t.Fatalf("no %v kill timer armed after the stdin close", exitGrace)
		}
		r.clk.fire(t, exitGrace)
		if !old.killed() {
			t.Fatal("the child was not killed when the grace ran out")
		}
		eventually(t, "the reaped child is forgotten", func() bool { return r.procCount() == 0 })
		r.prompt(s1, "again")
		r.expect(s1 + busy) // the reap itself emitted nothing
	})
	t.Run("a child that leaves on the close is never killed", func(t *testing.T) {
		r := newRig(t)
		r.setup = func(n int, f *fakeSess) { f.exitOnClose = true }
		r.idleCycle(s1)
		old := r.fake(s1)
		r.clk.fire(t, defaultIdleReap)
		eventually(t, "the child is forgotten", func() bool { return r.procCount() == 0 })
		if old.killed() || len(r.clk.pending(exitGrace)) != 0 {
			t.Fatalf("killed %v, grace timers left %d: a child that left needs no kill", old.killed(), len(r.clk.pending(exitGrace)))
		}
		if m := r.status(); len(m) != 0 {
			t.Fatalf("status = %v, want idle", m)
		}
	})
}

func TestIdleReapSkippedWhileTurnInFlight(t *testing.T) {
	r := newRig(t)
	r.prompt(s1, "one")
	r.prompt(s1, "two")
	r.expect(s1 + busy)
	if n := len(r.clk.pending(defaultIdleReap)); n != 0 {
		t.Fatalf("%d idle timers armed during a turn", n)
	}
	r.fake(s1).push(result("success", false)) // one of two results: still in flight
	eventually(t, "the first result was taken", func() bool {
		r.a.mu.Lock()
		defer r.a.mu.Unlock()
		return r.a.procs[s1].turns == 1
	})
	if n := len(r.clk.pending(defaultIdleReap)); n != 0 {
		t.Fatalf("%d idle timers armed with a prompt still queued", n)
	}
	r.fake(s1).push(result("success", false))
	r.expect(s1 + idle)
	eventually(t, "the idle timer is armed", func() bool { return len(r.clk.pending(defaultIdleReap)) == 1 })
	stale := r.clk.pending(defaultIdleReap)[0].f

	r.prompt(s1, "three") // a timer that already fired races a new prompt
	r.expect(s1 + busy)
	stale()
	if f := r.fake(s1); f.closes.Load() != 0 || f.killed() {
		t.Fatalf("a stale idle timer reaped a child in the middle of a turn (closes %d)", f.closes.Load())
	}

	r.fake(s1).push(result("success", false)) // idle again, now with a pending permission
	r.expect(s1 + idle)
	eventually(t, "the idle timer is armed", func() bool { return len(r.clk.pending(defaultIdleReap)) == 1 })
	r.a.mu.Lock()
	r.a.procs[s1].asks = []*perm{{}}
	r.a.mu.Unlock()
	r.clk.fire(t, defaultIdleReap)
	if f := r.fake(s1); f.closes.Load() != 0 {
		t.Fatal("reaped a child that has a pending permission")
	}
}

func TestPromptStopsReapTimer(t *testing.T) {
	r := newRig(t)
	r.idleCycle(s1)
	r.prompt(s1, "again")
	if len(r.clk.pending(defaultIdleReap)) != 0 {
		t.Fatal("a prompt left the idle timer running")
	}
	r.fake(s1).push(result("success", false))
	r.expect(s1+busy, s1+idle)
	eventually(t, "the timer is re-armed with the full interval", func() bool { return len(r.clk.pending(defaultIdleReap)) == 1 })
}

func TestRespawnAfterReapUsesResume(t *testing.T) {
	r := newRig(t)
	r.setup = func(n int, f *fakeSess) { f.exitOnClose = true }
	r.idleCycle(s1)
	r.clk.fire(t, defaultIdleReap)
	eventually(t, "the reaped child is forgotten", func() bool { return r.procCount() == 0 })
	r.prompt(s1, "back")
	r.expect(s1 + busy)
	if r.spawned() != 2 || r.overlap {
		t.Fatalf("spawned %d, overlap %v", r.spawned(), r.overlap)
	}
	cfg := r.spawns[1]
	argv, err := buildArgv(cfg.SessionID, cfg.PermissionMode)
	if err != nil {
		t.Fatalf("buildArgv: %v", err)
	}
	if i := slices.Index(argv, "--resume"); i < 0 || i+1 >= len(argv) || argv[i+1] != s1 {
		t.Fatalf("respawn argv = %v, want --resume %s", argv, s1)
	}
}

func TestShutdownWaitsAllChildrenBeforeClosingOut(t *testing.T) {
	r := newRig(t)
	release := make(chan struct{})
	r.setup = func(n int, f *fakeSess) {
		if n == 1 {
			f.hold = release // the first child takes a while to be waited for
		}
	}
	r.prompt(s1, "a")
	r.prompt(s2, "b")
	r.expect(s1+busy, s2+busy)
	f1, f2 := r.fake(s1), r.fake(s2)
	r.cancel()
	eventually(t, "every child's stdin was closed", func() bool {
		return f1.closes.Load() == 1 && f2.closes.Load() == 1 && len(r.clk.pending(shutdownGrace)) == 2
	})
	if f1.killed() || f2.killed() {
		t.Fatal("a child was killed before the shutdown grace ran out")
	}
	closedEarly := func() bool {
		select {
		case _, ok := <-r.out:
			return !ok
		default:
			return false
		}
	}
	if closedEarly() {
		t.Fatal("out closed while children were still running")
	}
	r.clk.fire(t, shutdownGrace)
	r.clk.fire(t, shutdownGrace)
	if !f1.killed() || !f2.killed() {
		t.Fatal("a child survived the shutdown grace")
	}
	// f1 is dead but not yet waited for: out must stay open until it is.
	eventually(t, "the second child was waited for", f2.ended)
	stays(t, r.out, "out closed before every child was waited for")
	close(release)
	select {
	case _, ok := <-r.out:
		if ok {
			t.Fatal("an event was delivered after the shutdown began")
		}
	case <-time.After(guard):
		t.Fatal("out never closed")
	}
	if !f1.ended() || !f2.ended() {
		t.Fatal("out closed before a child was waited for")
	}
	if err := r.a.SendPrompt(context.Background(), s1, "late"); err == nil || r.spawned() != 2 {
		t.Fatalf("SendPrompt after the shutdown: err %v, spawned %d; want a refusal and no spawn", err, r.spawned())
	}
}

func TestShutdownDropsUndeliveredEvents(t *testing.T) {
	r := newRig(t)
	r.setup = func(n int, f *fakeSess) { f.exitOnClose = true }
	r.prompt(s1, "a")
	r.prompt(s2, "b") // two busy events wait in the queue; nobody reads out
	r.cancel()
	eventually(t, "the shutdown began", func() bool { r.a.mu.Lock(); defer r.a.mu.Unlock(); return r.a.closing })
	select {
	case ev, ok := <-r.out:
		if ok {
			t.Fatalf("an undelivered event was flushed at shutdown: %s", label(ev))
		}
	case <-time.After(guard):
		t.Fatal("out never closed")
	}
}

func TestConnectCtxCancelNoChildSurvives(t *testing.T) {
	requireTreeOwnership(t)
	bin, _ := stubBin(t, ccstub.Script{Steps: []ccstub.Step{
		ccstub.Expect(ccstub.ExpectUser),
		ccstub.Emit(ccstub.Init(sidA)),
		ccstub.Hang(), // ignores the stdin close: only the kill ends it
	}})
	a, _ := connectRig(t, map[string]string{"TSUKURU_CLAUDE_BIN": bin}, noPath)
	a.shutdownGrace = 20 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch, err := a.Connect(ctx)
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if err := a.SendPrompt(ctx, sidA, "hello"); err != nil {
		t.Fatalf("SendPrompt: %v", err)
	}
	if ev := nextOf(t, ch); label(ev) != sidA+busy {
		t.Fatalf("event %q", label(ev))
	}
	a.mu.Lock()
	child := a.procs[sidA].s.(*stdioSession)
	a.mu.Unlock()
	cancel()
	for { // drain until the channel closes
		select {
		case _, ok := <-ch:
			if ok {
				continue
			}
		case <-time.After(guard):
			t.Fatal("the channel never closed")
		}
		break
	}
	select {
	case <-child.dead:
	default:
		t.Fatal("the channel closed while the child still ran")
	}
}

func TestStdoutEOFWithLiveProcessKeepsExitCodeThenKillsAfterGrace(t *testing.T) {
	t.Run("the child leaves within the grace: its real exit code is reported", func(t *testing.T) {
		r := newRig(t)
		r.setup = func(n int, f *fakeSess) { f.exitOnClose, f.code = true, 7 }
		r.prompt(s1, "x")
		r.expect(s1 + busy)
		f := r.fake(s1)
		f.closeOut() // stdout ends, the process lives
		ev := r.next()
		if label(ev) != s1+procExited || !strings.Contains(string(ev.Raw), "exit code 7") {
			t.Fatalf("event %s %s, want ProcessExited with the real exit code", label(ev), ev.Raw)
		}
		r.expect(s1 + idle)
		if f.killed() || f.closes.Load() != 1 {
			t.Fatalf("killed %v, closes %d: a child that leaves by itself must not be killed", f.killed(), f.closes.Load())
		}
	})
	t.Run("a child that never leaves is killed once the grace ran out", func(t *testing.T) {
		r := newRig(t)
		r.prompt(s1, "x")
		r.expect(s1 + busy)
		f := r.fake(s1)
		f.closeOut()
		eventually(t, "the stdin was closed", func() bool { return f.closes.Load() == 1 })
		if f.killed() || r.status()[s1] != "busy" {
			t.Fatalf("killed %v, status %v: the run is still in flight until the child is gone", f.killed(), r.status())
		}
		r.clk.fire(t, exitGrace)
		r.expect(s1+procExited, s1+idle)
		if !f.killed() {
			t.Fatal("never killed")
		}
	})
}
