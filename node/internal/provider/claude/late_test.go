package claude

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"tsukuru/node/internal/provider"
)

// lateTestWait differs from every other timer of the rig, so the fake clock can
// tell the late-wait bound apart from the idle reap.
const lateTestWait = 77 * time.Second

// lateTurn leaves s1 with its run ended while an ask is still pending and returns
// that ask's permission id.
func (r *rig) lateTurn() string {
	r.t.Helper()
	r.a.lateWait = lateTestWait
	r.busyTurn(s1)
	e := r.asked(s1, "req_1", "Bash", ls)
	r.fake(s1).push(result("success", false)) // the result beats the answer
	r.expect(s1 + idle)
	r.status() // returns once the result was fully handled
	return e.PermissionID
}

// reopen answers the late ask and requires busy then replied.
func (r *rig) reopen(pid string, rep provider.Reply) {
	r.t.Helper()
	if err := r.reply(s1, pid, rep); err != nil {
		r.t.Fatal(err)
	}
	r.expect(s1 + busy)
	r.replied(s1, pid)
}

func TestLateWaitDefaultsToTheIdleReapAndIsConfigurable(t *testing.T) {
	if a := New(Config{}); a.lateWait != defaultIdleReap {
		t.Fatalf("late wait = %v, want the idle reap default %v", a.lateWait, defaultIdleReap)
	}
	if a := New(Config{LateWait: 7 * time.Second}); a.lateWait != 7*time.Second {
		t.Fatalf("late wait = %v, want 7s", a.lateWait)
	}
}

func TestLateReplyReopensTurnUntilTheNextResult(t *testing.T) {
	for _, rep := range []provider.Reply{provider.Once, provider.Reject} {
		t.Run(string(rep), func(t *testing.T) {
			r := newRig(t)
			pid := r.lateTurn()
			r.reopen(pid, rep)
			if m := r.status(); m[s1] != "busy" {
				t.Fatalf("status = %v, want busy while the reopened turn runs", m)
			}
			if n := len(r.clk.pending(defaultIdleReap)); n != 0 {
				t.Fatalf("%d idle timers armed while the reopened turn runs", n)
			}
			if n := len(r.clk.pending(lateTestWait)); n != 1 {
				t.Fatalf("%d late-wait timers, want 1", n)
			}
			r.fake(s1).push(result("success", false))
			r.expect(s1 + idle)
			r.status()
			if n := len(r.clk.pending(lateTestWait)); n != 0 {
				t.Fatalf("the late-wait timer survived the result")
			}
			if n := len(r.clk.pending(defaultIdleReap)); n != 1 {
				t.Fatalf("%d idle timers after the reopened turn ended, want 1", n)
			}
		})
	}
}

func TestLateReplyErrorResultFailsTheReopenedTurn(t *testing.T) {
	r := newRig(t)
	r.reopen(r.lateTurn(), provider.Once)
	r.fake(s1).push(result("error_during_execution", true))
	r.expect(s1+" error:error_during_execution", s1+idle)
}

func TestLateReplyWithoutResultEndsAtTheBound(t *testing.T) {
	r := newRig(t)
	r.reopen(r.lateTurn(), provider.Once)
	stale := r.clk.pending(lateTestWait)[0].f
	r.clk.fire(t, lateTestWait)
	ev := r.next()
	if label(ev) != s1+" error:"+runErrorName {
		t.Fatalf("event = %q, want the fixed late-wait error", label(ev))
	}
	var e struct {
		Error struct{ Data struct{ Message string } }
	}
	if json.Unmarshal(ev.Raw, &e); e.Error.Data.Message != lateMessage {
		t.Fatalf("message = %q, want %q", e.Error.Data.Message, lateMessage)
	}
	if strings.Contains(string(ev.Raw), "SECRET") || strings.Contains(string(ev.Raw), "ls") {
		t.Fatalf("the late-wait error echoes a payload: %s", ev.Raw)
	}
	r.expect(s1 + idle)
	if m := r.status(); len(m) != 0 {
		t.Fatalf("status = %v after the bound, want idle", m)
	}
	if errs, _ := r.a.SessionErrors(r.ctx, []string{s1}); string(errs[s1]) != string(ev.Raw) {
		t.Fatalf("SessionErrors = %s, want the late-wait error", errs[s1])
	}
	if n := len(r.clk.pending(defaultIdleReap)); n != 1 {
		t.Fatalf("%d idle timers after the bound, want 1", n)
	}
	// A result that comes after the bound is nobody's; a stale bound does nothing.
	r.fake(s1).push(result("success", false))
	stale()
	r.status()
	select {
	case ev := <-r.out:
		t.Fatalf("event after the bound: %q", label(ev))
	case <-time.After(50 * time.Millisecond):
	}
}

func TestLateReplyOnlyReopensAnEndedTurn(t *testing.T) {
	r := newRig(t)
	r.a.lateWait = lateTestWait
	r.busyTurn(s1)
	e := r.asked(s1, "req_1", "Bash", ls)
	if err := r.reply(s1, e.PermissionID, provider.Once); err != nil {
		t.Fatal(err)
	}
	r.replied(s1, e.PermissionID) // no second busy: the turn was still open
	if n := len(r.clk.pending(lateTestWait)); n != 0 {
		t.Fatalf("a late-wait timer for a turn that never ended")
	}
}

func TestAbortDuringReopenedTurn(t *testing.T) {
	r := newRig(t)
	r.reopen(r.lateTurn(), provider.Once)
	stale := r.clk.pending(lateTestWait)[0].f
	r.abort(s1)
	if r.fake(s1).interruptCount() != 1 {
		t.Fatal("the reopened turn was not interrupted")
	}
	r.fake(s1).push(interrupted())
	r.expect(s1+" error:"+abortedName, s1+idle)
	r.status()
	if n := len(r.clk.pending(lateTestWait)); n != 0 {
		t.Fatalf("the late-wait timer survived the abort")
	}
	stale()
	select {
	case ev := <-r.out:
		t.Fatalf("event from a stale bound: %q", label(ev))
	case <-time.After(50 * time.Millisecond):
	}
}

func TestPromptDuringReopenedTurnTakesItOver(t *testing.T) {
	r := newRig(t)
	r.reopen(r.lateTurn(), provider.Once)
	r.prompt(s1, "next") // already busy: no second busy
	r.status()
	if n := len(r.clk.pending(lateTestWait)); n != 0 {
		t.Fatalf("the late-wait timer survived a prompt that took the turn over")
	}
	r.fake(s1).push(result("success", false))
	r.expect(s1 + idle)
}

func TestReopenedTurnUndoneWhenTheAnswerFails(t *testing.T) {
	r := newRig(t)
	pid := r.lateTurn()
	r.fake(s1).setAnswerErr(errUnreachable)
	if err := r.reply(s1, pid, provider.Once); err == nil {
		t.Fatal("reply succeeded with a failing write")
	}
	r.expect(s1+busy, s1+idle)
	if n := len(r.clk.pending(lateTestWait)); n != 0 {
		t.Fatalf("the late-wait timer survived a failed answer")
	}
	if got := r.unresolved(); len(got) != 1 || got[0] != pid {
		t.Fatalf("unresolved = %v, want the ask still pending", got)
	}
	if m := r.status(); m[s1] != "busy" {
		t.Fatalf("status = %v, want busy while the ask is pending", m)
	}
}
