package claude

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"
	"testing"
	"time"

	"tsukuru/node/internal/provider"
	"tsukuru/node/internal/provider/claude/ccstub"
)

// testGrace is the injected abort grace. It differs from the exit grace so the fake
// clock can tell the watchdog from the kill timers.
const testGrace = 3 * time.Second

const (
	abortedErr  = " error:MessageAbortedError"
	interruptTR = "aborted_streaming"
)

func newAbortRig(t *testing.T) *rig {
	t.Helper()
	r := newRig(t)
	r.a.abortGrace = testGrace
	return r
}

// interrupted is the result the CLI sends for a turn that was interrupted.
func interrupted() Message {
	return Message{Kind: KindResult, Type: "result", Subtype: "error_during_execution", IsError: true, TerminalReason: interruptTR}
}

// abort calls Abort and fails if it does not return: it must never wait for the turn.
func (r *rig) abort(sid string) {
	r.t.Helper()
	done := make(chan error, 1)
	go func() { done <- r.a.Abort(r.ctx, sid) }()
	select {
	case err := <-done:
		if err != nil {
			r.t.Fatalf("Abort(%s): %v", sid, err)
		}
	case <-time.After(guard):
		r.t.Fatalf("Abort(%s) did not return", sid)
	}
}

func TestAbortGraceDefaultsTo5sAndIsConfigurable(t *testing.T) {
	if a := New(Config{}); a.abortGrace != 5*time.Second {
		t.Fatalf("default abort grace = %v, want 5s", a.abortGrace)
	}
	if a := New(Config{AbortGrace: 9 * time.Second}); a.abortGrace != 9*time.Second {
		t.Fatalf("abort grace = %v, want 9s", a.abortGrace)
	}
}

func TestAbortWithPendingDeniesInterruptTrueAndEmitsReplied(t *testing.T) {
	t.Run("denies oldest first, then interrupts", func(t *testing.T) {
		r := newAbortRig(t)
		r.busyTurn(s1)
		e1 := r.asked(s1, "req_1", "Bash", ls)
		e2 := r.asked(s1, "req_2", "Bash", ls)
		r.abort(s1)
		r.replied(s1, e1.PermissionID)
		r.replied(s1, e2.PermissionID)
		f := r.fake(s1)
		ans := f.answers()
		if len(ans) != 2 || ans[0].requestID != "req_1" || ans[1].requestID != "req_2" {
			t.Fatalf("answers = %+v, want req_1 then req_2", ans)
		}
		for _, a := range ans {
			if a.d.allow || !a.d.interrupt {
				t.Fatalf("answer %+v, want a deny with interrupt:true", a)
			}
		}
		if got := f.writes(); !slices.Equal(got, []string{"answer", "answer", "interrupt"}) {
			t.Fatalf("writes = %v, want both denials before the interrupt", got)
		}
		if ids := r.unresolved(); len(ids) != 0 {
			t.Fatalf("unresolved = %v after the abort", ids)
		}
		if err := r.reply(s1, e1.PermissionID, provider.Once); !errors.Is(err, provider.ErrAlreadyResolved) {
			t.Fatalf("reply after the abort = %v, want ErrAlreadyResolved", err)
		}
	})
	t.Run("on the wire", func(t *testing.T) {
		a, ch := connected(t, ccstub.Script{Steps: []ccstub.Step{ccstub.Expect(ccstub.ExpectUser),
			ccstub.Emit(ccstub.Ask("req_1", "Bash", "toolu_1", ls)), ccstub.Expect(ccstub.ExpectControlResponse),
			ccstub.Expect(ccstub.ExpectInterrupt), ccstub.Emit(ccstub.Interrupted(s1))}})
		if err := a.SendPrompt(t.Context(), s1, "go"); err != nil {
			t.Fatal(err)
		}
		for ev := nextOf(t, ch); ev.Type != provider.PermissionAsked; ev = nextOf(t, ch) {
		}
		if err := a.Abort(t.Context(), s1); err != nil {
			t.Fatal(err)
		}
		for ev := nextOf(t, ch); label(ev) != s1+idle; ev = nextOf(t, ch) {
		}
		lg, err := ccstub.ReadLog(os.Getenv(ccstub.EnvLog))
		if err != nil || len(lg.Stdin) != 3 {
			t.Fatalf("stub log: %v, %d stdin lines", err, len(lg.Stdin))
		}
		for i, want := range map[int]string{
			1: `{"type":"control_response","response":{"subtype":"success","request_id":"req_1","response":` +
				`{"behavior":"deny","message":"Aborted in Tsukuru","interrupt":true}}}`,
			2: `{"type":"control_request","request_id":"tsk_1","request":{"subtype":"interrupt"}}`,
		} {
			var got, exp map[string]any
			if json.Unmarshal([]byte(lg.Stdin[i]), &got) != nil || json.Unmarshal([]byte(want), &exp) != nil || !reflect.DeepEqual(got, exp) {
				t.Fatalf("frame %d = %s, want %s", i, lg.Stdin[i], want)
			}
		}
	})
}

// An ask whose reply is already being written is that reply's to finish: the abort
// must neither write a second answer for it nor wait for the first.
func TestAbortLeavesAnAskWhoseReplyIsInFlight(t *testing.T) {
	r := newAbortRig(t)
	r.busyTurn(s1)
	e := r.asked(s1, "req_1", "Bash", ls)
	f := r.fake(s1)
	f.gate = make(chan struct{})
	first := make(chan error, 1)
	go func() { first <- r.reply(s1, e.PermissionID, provider.Once) }()
	eventually(t, "the reply's write started", func() bool { return f.entered.Load() == 1 })
	done := make(chan struct{})
	go func() { r.a.Abort(r.ctx, s1); close(done) }()
	select {
	case <-done:
	case <-time.After(guard):
		close(f.gate)
		t.Fatal("Abort waited for, or repeated, the answer already in flight")
	}
	close(f.gate)
	if err := <-first; err != nil {
		t.Fatalf("reply = %v", err)
	}
	if ans := f.answers(); len(ans) != 1 || !ans[0].d.allow || f.entered.Load() != 1 {
		t.Fatalf("answers %+v, calls %d; want only the reply's own allow", ans, f.entered.Load())
	}
	if got := f.writes(); !slices.Equal(got, []string{"interrupt", "answer"}) && !slices.Equal(got, []string{"answer", "interrupt"}) {
		t.Fatalf("writes = %v", got)
	}
	r.replied(s1, e.PermissionID)
	f.push(interrupted())
	r.expect(s1+abortedErr, s1+idle) // exactly one replied: nothing between
}

func TestAbortTwiceInterruptsOnce(t *testing.T) {
	r := newAbortRig(t)
	r.busyTurn(s1)
	r.abort(s1)
	r.abort(s1)
	if f := r.fake(s1); f.interruptCount() != 1 || len(r.clk.pending(testGrace)) != 1 {
		t.Fatalf("interrupts %d, watchdogs %d; want one of each", f.interruptCount(), len(r.clk.pending(testGrace)))
	}
}

func TestAbortSendsInterruptAndReturnsWithoutWaiting(t *testing.T) {
	r := newAbortRig(t)
	r.busyTurn(s1)
	r.abort(s1) // the child never answers: Abort must return anyway
	f := r.fake(s1)
	if f.interruptCount() != 1 || f.killed() || f.closes.Load() != 0 {
		t.Fatalf("interrupts %d, killed %v, closes %d; want one interrupt and the child left alone", f.interruptCount(), f.killed(), f.closes.Load())
	}
	if len(r.clk.pending(testGrace)) != 1 {
		t.Fatalf("no %v watchdog armed after the interrupt", testGrace)
	}
	if m := r.status(); m[s1] != "busy" {
		t.Fatalf("status = %v, want busy until the turn ends", m)
	}
	stays(t, r.out, "an event arrived before the turn ended")
}

func TestAbortInterruptedResultEmitsMessageAbortedErrorThenIdle(t *testing.T) {
	for _, tc := range []struct {
		name string
		res  Message
	}{
		{"an interrupted result", interrupted()},
		{"any result ends the aborted run", result("success", false)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newAbortRig(t)
			r.busyTurn(s1)
			r.prompt(s1, "queued behind it") // its run dies with the process
			r.abort(s1)
			f := r.fake(s1)
			f.push(tc.res)
			ev := r.next()
			var raw struct {
				Error struct {
					Name string
					Data struct{ Message string }
				}
			}
			if json.Unmarshal(ev.Raw, &raw) != nil || ev.Type != provider.SessionError ||
				raw.Error.Name != "MessageAbortedError" || raw.Error.Data.Message != "Aborted" {
				t.Fatalf("event = %s %s, want session.error MessageAbortedError \"Aborted\"", ev.Type, ev.Raw)
			}
			r.expect(s1 + idle)
			if f.closes.Load() != 1 || f.killed() {
				t.Fatalf("closes %d, killed %v: the stdin closes first, the kill waits", f.closes.Load(), f.killed())
			}
			if len(r.clk.pending(testGrace)) != 0 || len(r.clk.pending(abortKillGrace)) != 1 {
				t.Fatalf("watchdog left %d, kill timers %d; want the watchdog stopped and one kill timer",
					len(r.clk.pending(testGrace)), len(r.clk.pending(abortKillGrace)))
			}
			if m := r.status(); len(m) != 0 {
				t.Fatalf("status = %v, want idle", m)
			}
			if errs, _ := r.a.SessionErrors(r.ctx, []string{s1}); len(errs) != 1 {
				t.Fatalf("session errors = %v, want the aborted error", errs)
			}
			r.clk.fire(t, abortKillGrace) // a child that ignores the close is killed
			if !f.killed() {
				t.Fatal("the child was not killed when the grace ran out")
			}
			eventually(t, "the aborted child is forgotten", func() bool { return r.procCount() == 0 })
			stays(t, r.out, "an event followed the end of the abort")
		})
	}
}

func TestAbortWatchdogKillsTreeAfterGrace(t *testing.T) {
	r := newAbortRig(t)
	r.busyTurn(s1)
	r.prompt(s1, "queued behind it")
	r.abort(s1)
	f := r.fake(s1)
	r.clk.fire(t, testGrace) // the interrupted result never came
	r.expect(s1+abortedErr, s1+idle)
	if !f.killed() {
		t.Fatal("the tree was not killed when the grace ran out")
	}
	eventually(t, "the killed child is forgotten", func() bool { return r.procCount() == 0 })
	if m := r.status(); len(m) != 0 {
		t.Fatalf("status = %v, want idle", m)
	}
	stays(t, r.out, "the queued prompt's run produced events after the kill") // dropped, not failed
}

func TestAbortNoLiveChildOrIdleIsNoop(t *testing.T) {
	r := newAbortRig(t)
	r.abort(s1) // no child at all
	if r.spawned() != 0 {
		t.Fatalf("spawned %d children for an abort", r.spawned())
	}
	r.idleCycle(s1)
	r.abort(s1) // an idle child
	f := r.fake(s1)
	if f.interruptCount() != 0 || len(f.writes()) != 0 || len(r.clk.pending(testGrace)) != 0 {
		t.Fatalf("interrupts %d, writes %v, watchdogs %d; want none", f.interruptCount(), f.writes(), len(r.clk.pending(testGrace)))
	}
	if len(r.clk.pending(defaultIdleReap)) != 1 {
		t.Fatal("the no-op abort disturbed the idle timer")
	}
	stays(t, r.out, "an event came out of a no-op abort")
}

func TestAbortReturnsWithUndrainedOut(t *testing.T) {
	r := newAbortRig(t) // nobody reads r.out
	for i := 0; i < 5; i++ {
		sid := fmt.Sprintf("sess-%d", i)
		r.prompt(sid, "go")
		r.fake(sid).push(ask("req_1", "Bash", ls))
		eventually(t, "the ask is pending", func() bool { return len(r.unresolved()) == 1 })
		r.abort(sid)
		if ids := r.unresolved(); len(ids) != 0 {
			t.Fatalf("unresolved = %v after abort %d", ids, i)
		}
	}
	if r.a.pump.size() == 0 {
		t.Fatal("no event waits in the pump: the test did not leave out undrained")
	}
}

func TestAbortInterruptWriteErrorFallsBackToKill(t *testing.T) {
	for _, err := range []error{errPipeClosed, errWriteTimeout, errors.New("boom")} {
		t.Run(err.Error(), func(t *testing.T) {
			r := newAbortRig(t)
			r.setup = func(_ int, f *fakeSess) { f.interruptErr = err }
			r.busyTurn(s1)
			e := r.asked(s1, "req_1", "Bash", ls)
			r.abort(s1) // the failure is handled, not returned
			r.replied(s1, e.PermissionID)
			r.expect(s1+abortedErr, s1+idle)
			if !r.fake(s1).killed() {
				t.Fatal("a failed interrupt must kill the child")
			}
			if len(r.clk.pending(testGrace)) != 0 {
				t.Fatal("a watchdog was armed for an interrupt that never left")
			}
			eventually(t, "the killed child is forgotten", func() bool { return r.procCount() == 0 })
		})
	}
}

func TestAbortCancelRequestAfterInterruptIsIdempotent(t *testing.T) {
	r := newAbortRig(t)
	r.busyTurn(s1)
	e := r.asked(s1, "req_1", "Bash", ls)
	r.abort(s1)
	r.replied(s1, e.PermissionID)
	f := r.fake(s1)
	// The CLI withdraws the ask Tsukuru already denied, then ends the turn (live check L5).
	f.push(Message{Kind: KindControlCancel, Type: "control_cancel_request", RequestID: "req_1"})
	f.push(interrupted())
	r.expect(s1+abortedErr, s1+idle) // no second replied in between
	stays(t, r.out, "a second event followed")
}

func TestAbortWatchdogRacingSendPromptNeverTwoLiveChildren(t *testing.T) {
	r := newAbortRig(t)
	r.busyTurn(s1)
	r.abort(s1)
	first := r.promptAsync(s1, "a")
	stays(t, first, "SendPrompt returned while the aborted child was still running")
	if r.spawned() != 1 {
		t.Fatalf("spawned %d while the aborted child still ran", r.spawned())
	}
	const n = 10
	done := []<-chan error{first}
	for i := 0; i < n; i++ {
		done = append(done, r.promptAsync(s1, "b"))
	}
	r.clk.fire(t, testGrace) // the watchdog fires while the prompts race it
	for _, d := range done {
		select {
		case err := <-d:
			if err != nil {
				t.Fatalf("SendPrompt: %v", err)
			}
		case <-time.After(guard):
			t.Fatal("a SendPrompt never completed")
		}
	}
	if r.spawned() != 2 || r.overlap {
		t.Fatalf("spawned %d, overlap %v: want one respawn and never two live children", r.spawned(), r.overlap)
	}
	if got := len(r.fake(s1).texts()); got != n+1 {
		t.Fatalf("the new child got %d prompts, want %d", got, n+1)
	}
}

// The child of an aborted run is retiring from the moment the run ends, not only once
// it is gone: a prompt must wait for it and never be written to it.
func TestPromptAfterAbortWaitsForTheRetiredChild(t *testing.T) {
	r := newAbortRig(t) // the first child ignores its stdin close: only the kill ends it
	r.busyTurn(s1)
	r.abort(s1)
	old := r.fake(s1)
	old.push(interrupted())
	r.expect(s1+abortedErr, s1+idle)
	next := r.promptAsync(s1, "again")
	stays(t, next, "SendPrompt returned while the retired child still ran")
	if r.spawned() != 1 || len(old.texts()) != 1 {
		t.Fatalf("spawned %d, the old child got %q: the prompt must wait", r.spawned(), old.texts())
	}
	r.clk.fire(t, abortKillGrace)
	select {
	case err := <-next:
		if err != nil {
			t.Fatalf("SendPrompt: %v", err)
		}
	case <-time.After(guard):
		t.Fatal("SendPrompt never completed after the retired child was killed")
	}
	if r.spawned() != 2 || r.overlap || !slices.Equal(r.fake(s1).texts(), []string{"again"}) {
		t.Fatalf("spawned %d, overlap %v, new child got %q", r.spawned(), r.overlap, r.fake(s1).texts())
	}
}

func TestPromptAfterAbortRespawnsWithResume(t *testing.T) {
	r := newAbortRig(t)
	r.setup = func(n int, f *fakeSess) { f.exitOnClose = n == 1 } // the aborted child leaves when its stdin closes
	r.busyTurn(s1)
	r.abort(s1)
	r.fake(s1).push(interrupted())
	r.expect(s1+abortedErr, s1+idle)
	r.prompt(s1, "again")
	r.expect(s1 + busy)
	if r.spawned() != 2 || r.overlap {
		t.Fatalf("spawned %d, overlap %v", r.spawned(), r.overlap)
	}
	cfg := r.spawns[1]
	argv, err := buildArgv(cfg.SessionID, cfg.PermissionMode)
	if i := slices.Index(argv, "--resume"); err != nil || i < 0 || argv[i+1] != s1 {
		t.Fatalf("respawn argv = %v (%v), want --resume %s", argv, err, s1)
	}
	if got := r.fake(s1).texts(); !slices.Equal(got, []string{"again"}) {
		t.Fatalf("the new child got %q", got)
	}
}
