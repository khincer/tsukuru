package claude

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"tsukuru/node/internal/provider"
	"tsukuru/node/internal/provider/claude/ccstub"
)

var ccpID = regexp.MustCompile(`^ccp_[0-9a-f]{16}$`)

// ask is a can_use_tool control_request as the decoder returns it.
func ask(reqID, tool string, input map[string]any) Message {
	req, _ := json.Marshal(map[string]any{"subtype": "can_use_tool", "tool_name": tool, "input": input, "tool_use_id": "toolu_" + reqID})
	return Message{Kind: KindControlRequest, Type: "control_request", RequestID: reqID, Request: req}
}

var ls = map[string]any{"command": "ls"}

// busyTurn starts a run on sid and consumes its busy event.
func (r *rig) busyTurn(sid string) {
	r.t.Helper()
	r.prompt(sid, "go")
	r.expect(sid + busy)
}

// asked makes sid's child ask and returns the permission.asked event.
func (r *rig) asked(sid, reqID, tool string, input map[string]any) provider.Event {
	r.t.Helper()
	r.fake(sid).push(ask(reqID, tool, input))
	ev := r.next()
	if ev.Type != provider.PermissionAsked || ev.SessionID != sid {
		r.t.Fatalf("event = %q for %q, want permission.asked for %q", ev.Type, ev.SessionID, sid)
	}
	return ev
}

func (r *rig) reply(sid, pid string, rep provider.Reply) error {
	return r.a.ReplyPermission(r.ctx, sid, pid, rep)
}

func (r *rig) unresolved() []string {
	ids, _ := r.a.UnresolvedPermissions(r.ctx)
	return ids
}

// replied reads the next event and requires it to be the replied of pid.
func (r *rig) replied(sid, pid string) {
	r.t.Helper()
	if ev := r.next(); ev.Type != provider.PermissionReplied || ev.PermissionID != pid || ev.SessionID != sid {
		r.t.Fatalf("event = %+v, want replied %q of %q", ev, pid, sid)
	}
}

func TestAskedPermissionMintedIDFormat(t *testing.T) {
	r := newRig(t)
	r.busyTurn(s1)
	ev := r.asked(s1, "req_1", "Bash", ls)
	if !ccpID.MatchString(ev.PermissionID) || ev.PermissionID == "req_1" {
		t.Fatalf("PermissionID = %q, want ccp_ + 16 hex, never the native id", ev.PermissionID)
	}
	var raw map[string]any
	if err := json.Unmarshal(ev.Raw, &raw); err != nil || raw["action"] != "Bash" || raw["tool_name"] != "Bash" ||
		!reflect.DeepEqual(raw["resources"], []any{"ls"}) || raw["request_id"] != "req_1" ||
		raw["tool_use_id"] != "toolu_req_1" || !reflect.DeepEqual(raw["input"], map[string]any{"command": "ls"}) {
		t.Fatalf("Raw = %s (%v)", ev.Raw, err)
	}
	ids := []string{ev.PermissionID}
	for i := 0; i < 50; i++ {
		e := r.asked(s1, fmt.Sprintf("more_%d", i), "Bash", ls)
		if !ccpID.MatchString(e.PermissionID) {
			t.Fatalf("PermissionID = %q", e.PermissionID)
		}
		ids = append(ids, e.PermissionID)
	}
	got := r.unresolved()
	slices.Sort(ids)
	if !slices.Equal(got, ids) || len(slices.Compact(ids)) != 51 {
		t.Fatalf("unresolved %v, want the 51 distinct minted ids %v", got, ids)
	}
}

func TestMintedIDsUniqueAcrossProcessesWithEqualRequestID(t *testing.T) {
	r := newRig(t)
	r.busyTurn(s1)
	r.busyTurn(s2)
	e1 := r.asked(s1, "req_1", "Bash", ls)
	e2 := r.asked(s2, "req_1", "Bash", ls) // the same native id from another process
	if e1.PermissionID == e2.PermissionID {
		t.Fatalf("both asks got %q", e1.PermissionID)
	}
	if err := r.reply(s1, e2.PermissionID, provider.Once); !errors.Is(err, provider.ErrAlreadyResolved) {
		t.Fatalf("a reply under the wrong session = %v, want ErrAlreadyResolved", err)
	}
	if err := r.reply(s2, e2.PermissionID, provider.Once); err != nil {
		t.Fatal(err)
	}
	if len(r.fake(s1).answers()) != 0 || len(r.fake(s2).answers()) != 1 {
		t.Fatalf("answers: s1 %d, s2 %d; each reply must reach its own process", len(r.fake(s1).answers()), len(r.fake(s2).answers()))
	}
	if err := r.reply(s1, e1.PermissionID, provider.Reject); err != nil {
		t.Fatal(err)
	}
	if a := r.fake(s1).answers(); len(a) != 1 || a[0].requestID != "req_1" || a[0].d.allow {
		t.Fatalf("s1 answers = %+v", a)
	}
}

func TestToolInputOnlyInScrubbedAskedRaw(t *testing.T) {
	const secret = "sk-ant-TOKENLIKE0123456789abcdef"
	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	r := newRig(t)
	r.busyTurn(s1)
	input := map[string]any{"command": "curl -H 'Authorization: " + secret + "' https://example.test"}
	e1 := r.asked(s1, "req_1", "Bash", input)
	e2 := r.asked(s1, "req_2", "Bash", input)
	f := r.fake(s1)
	f.setAnswerErr(errors.New("write failed"))
	errs := []error{r.reply(s1, e1.PermissionID, provider.Once)}
	f.setAnswerErr(nil)
	errs = append(errs, r.reply(s1, e1.PermissionID, "always"), r.reply(s1, "ccp_0000000000000000", provider.Once),
		r.reply(s1, e1.PermissionID, provider.Reject)) // the one that lands
	f.end() // e2 is dropped with the child
	evs := []provider.Event{e1, e2}
	for len(evs) < 6 {
		evs = append(evs, r.next())
	}
	for i, ev := range evs {
		has := strings.Contains(string(ev.Raw), secret) || strings.Contains(ev.PermissionID, secret)
		if has != (ev.Type == provider.PermissionAsked) {
			t.Fatalf("event %d (%s): token present = %v; it may appear in the asked Raw only", i, ev.Type, has)
		}
	}
	for _, err := range errs {
		if err != nil && strings.Contains(err.Error(), secret) {
			t.Fatalf("error %q carries tool input", err)
		}
	}
	if m, _ := r.a.SessionErrors(r.ctx, []string{s1}); strings.Contains(string(m[s1]), secret) || strings.Contains(logs.String(), secret) {
		t.Fatalf("tool input leaked into the session error %q or the log %q", m[s1], logs.String())
	}
}

// onWire drives a real ccstub child that asks once and is answered with rep. It returns
// the control_response frame the child received and the one wantBody describes.
func onWire(t *testing.T, input map[string]any, rep provider.Reply, wantBody string) (got, want map[string]any) {
	t.Helper()
	a, ch := connected(t, ccstub.Script{Steps: []ccstub.Step{ccstub.Expect(ccstub.ExpectUser),
		ccstub.Emit(ccstub.Ask("req_1", "Bash", "toolu_1", input)), ccstub.Expect(ccstub.ExpectControlResponse),
		ccstub.Emit(ccstub.Result(s1, "done"))}})
	if err := a.SendPrompt(t.Context(), s1, "go"); err != nil {
		t.Fatal(err)
	}
	ev := nextOf(t, ch)
	for ev.Type != provider.PermissionAsked {
		ev = nextOf(t, ch)
	}
	if err := a.ReplyPermission(t.Context(), s1, ev.PermissionID, rep); err != nil {
		t.Fatal(err)
	}
	for ev = nextOf(t, ch); ev.Type != provider.SessionStatus || !strings.Contains(string(ev.Raw), "idle"); ev = nextOf(t, ch) {
	} // the run completed: the frame is in the stub's log
	lg, err := ccstub.ReadLog(os.Getenv(ccstub.EnvLog))
	if err != nil || len(lg.Stdin) != 2 {
		t.Fatalf("stub log: %v, %d stdin lines", err, len(lg.Stdin))
	}
	env := `{"type":"control_response","response":{"subtype":"success","request_id":"req_1","response":` + wantBody + `}}`
	if json.Unmarshal([]byte(lg.Stdin[1]), &got) != nil || json.Unmarshal([]byte(env), &want) != nil {
		t.Fatalf("undecodable frame %q or want %q", lg.Stdin[1], env)
	}
	return got, want
}

func TestReplyOnceWritesAllowWithUpdatedInput(t *testing.T) {
	t.Run("on the wire", func(t *testing.T) {
		input := map[string]any{"command": "echo hi", "description": "greet", "timeout": 5}
		got, want := onWire(t, input, provider.Once, `{"behavior":"allow","updatedInput":{"command":"echo hi","description":"greet","timeout":5}}`)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("frame = %v, want %v", got, want)
		}
	})
	t.Run("the whole input is echoed although the Raw dropped it", func(t *testing.T) {
		r := newRig(t)
		r.busyTurn(s1)
		big := map[string]any{"command": strings.Repeat("x", maxInputBytes+10)}
		e := r.asked(s1, "req_1", "Bash", big)
		if !strings.Contains(string(e.Raw), `"input_truncated":true`) {
			t.Fatal("the Raw was expected to drop the oversized input")
		}
		if err := r.reply(s1, e.PermissionID, provider.Once); err != nil {
			t.Fatal(err)
		}
		a := r.fake(s1).answers()
		var got map[string]any
		if len(a) != 1 || !a[0].d.allow || json.Unmarshal(a[0].d.input, &got) != nil || !reflect.DeepEqual(got, big) {
			t.Fatalf("answers = %d entries, allow/input did not echo the original", len(a))
		}
	})
}

func TestReplyRejectWritesDenyFixedMessageInterruptFalse(t *testing.T) {
	// The exact frame also proves a deny carries no updatedInput and none of the input.
	got, want := onWire(t, map[string]any{"command": "rm -rf build"}, provider.Reject,
		`{"behavior":"deny","message":"Rejected in Tsukuru","interrupt":false}`)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("frame = %v, want %v", got, want)
	}
}

func TestReplyAlwaysRefusedBeforeAnyWrite(t *testing.T) {
	r := newRig(t)
	r.busyTurn(s1)
	e := r.asked(s1, "req_1", "Bash", ls)
	for _, bad := range []provider.Reply{"always", "ONCE", ""} {
		if err := r.reply(s1, e.PermissionID, bad); err == nil || errors.Is(err, provider.ErrAlreadyResolved) {
			t.Fatalf("reply %q = %v, want a refusal", bad, err)
		}
	}
	if err := r.reply(s1, "ccp_0000000000000000", "always"); err == nil || errors.Is(err, provider.ErrAlreadyResolved) {
		t.Fatalf("an unknown id with a bad reply = %v, want the refusal", err)
	}
	f := r.fake(s1)
	if f.entered.Load() != 0 || !slices.Equal(r.unresolved(), []string{e.PermissionID}) {
		t.Fatalf("a refused reply wrote (%d calls) or resolved the ask (%v)", f.entered.Load(), r.unresolved())
	}
	if err := r.reply(s1, e.PermissionID, provider.Once); err != nil || len(f.answers()) != 1 {
		t.Fatalf("a later valid reply = %v, answers %d", err, len(f.answers()))
	}
}

func TestDoubleReplyErrAlreadyResolved(t *testing.T) {
	t.Run("sequential", func(t *testing.T) {
		r := newRig(t)
		r.busyTurn(s1)
		e := r.asked(s1, "req_1", "Bash", ls)
		if err := r.reply(s1, e.PermissionID, provider.Once); err != nil {
			t.Fatal(err)
		}
		for _, rep := range []provider.Reply{provider.Once, provider.Reject} {
			if err := r.reply(s1, e.PermissionID, rep); !errors.Is(err, provider.ErrAlreadyResolved) {
				t.Fatalf("second reply %q = %v", rep, err)
			}
		}
		if n := len(r.fake(s1).answers()); n != 1 {
			t.Fatalf("the child got %d answers, want 1", n)
		}
		r.replied(s1, e.PermissionID)
	})
	t.Run("while the first write is in flight", func(t *testing.T) {
		r := newRig(t)
		r.busyTurn(s1)
		e := r.asked(s1, "req_1", "Bash", ls)
		f := r.fake(s1)
		f.gate = make(chan struct{})
		first := make(chan error, 1)
		go func() { first <- r.reply(s1, e.PermissionID, provider.Once) }()
		eventually(t, "the first write started", func() bool { return f.entered.Load() == 1 })
		second := make(chan error, 1)
		go func() { second <- r.reply(s1, e.PermissionID, provider.Reject) }()
		select {
		case err := <-second:
			if !errors.Is(err, provider.ErrAlreadyResolved) {
				t.Fatalf("a reply racing the first = %v, want ErrAlreadyResolved", err)
			}
		case <-time.After(guard):
			close(f.gate)
			t.Fatal("a reply racing the first write was not refused")
		}
		close(f.gate)
		if err := <-first; err != nil || len(f.answers()) != 1 || f.entered.Load() != 1 {
			t.Fatalf("first = %v, answers %d, calls %d", err, len(f.answers()), f.entered.Load())
		}
	})
}

func TestReplyWriteFailureKeepsTheAskPending(t *testing.T) {
	r := newRig(t)
	r.busyTurn(s1)
	e := r.asked(s1, "req_1", "Bash", ls)
	f := r.fake(s1)
	f.setAnswerErr(errors.New("write failed"))
	if err := r.reply(s1, e.PermissionID, provider.Once); err == nil || errors.Is(err, provider.ErrAlreadyResolved) {
		t.Fatalf("failed write = %v, want its error", err)
	}
	f.setAnswerErr(errPipeClosed) // the child is gone: nothing left to answer
	if err := r.reply(s1, e.PermissionID, provider.Once); !errors.Is(err, provider.ErrAlreadyResolved) {
		t.Fatalf("dead pipe = %v, want ErrAlreadyResolved", err)
	}
	f.setAnswerErr(nil)
	if !slices.Equal(r.unresolved(), []string{e.PermissionID}) {
		t.Fatalf("a failed write dropped the ask: %v", r.unresolved())
	}
	if err := r.reply(s1, e.PermissionID, provider.Once); err != nil {
		t.Fatalf("retry = %v", err)
	}
}

func TestUnknownPidAfterRestartErrAlreadyResolved(t *testing.T) {
	old := newRig(t)
	old.busyTurn(s1)
	e := old.asked(s1, "req_1", "Bash", ls)

	fresh := newRig(t) // the Node restarted: a new adapter that never saw the id
	for _, rep := range []provider.Reply{provider.Once, provider.Reject} {
		if err := fresh.reply(s1, e.PermissionID, rep); !errors.Is(err, provider.ErrAlreadyResolved) {
			t.Fatalf("restart: reply %q = %v, want ErrAlreadyResolved", rep, err)
		}
	}
	if ids := fresh.unresolved(); len(ids) != 0 || fresh.spawned() != 0 {
		t.Fatalf("a fresh adapter lists %v and spawned %d", ids, fresh.spawned())
	}
}

func TestReplyPermissionReturnsWithUndrainedOut(t *testing.T) {
	r := newRig(t) // nobody reads r.out
	r.prompt(s1, "go")
	r.fake(s1).push(ask("req_1", "Bash", ls))
	eventually(t, "the ask was taken", func() bool { return len(r.unresolved()) == 1 })
	pid := r.unresolved()[0]
	done := make(chan error, 1)
	go func() { done <- r.reply(s1, pid, provider.Once) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(guard):
		t.Fatal("ReplyPermission waited for the event consumer")
	}
	r.expect(s1 + busy)
	if ev := r.next(); ev.Type != provider.PermissionAsked || ev.PermissionID != pid {
		t.Fatalf("event = %+v", ev)
	}
	r.replied(s1, pid)
}

func TestControlCancelRequestDropsPending(t *testing.T) {
	r := newRig(t)
	r.busyTurn(s1)
	e := r.asked(s1, "req_1", "Bash", ls)
	f := r.fake(s1)
	f.push(Message{Kind: KindControlCancel, RequestID: "no-such-request"}) // unknown: ignored
	f.push(Message{Kind: KindControlCancel, RequestID: "req_1"})
	r.replied(s1, e.PermissionID)
	if ids := r.unresolved(); len(ids) != 0 {
		t.Fatalf("a cancelled ask is still listed: %v", ids)
	}
	if err := r.reply(s1, e.PermissionID, provider.Once); !errors.Is(err, provider.ErrAlreadyResolved) || len(f.answers()) != 0 {
		t.Fatalf("reply after cancel = %v, answers %d", err, len(f.answers()))
	}
	f.push(Message{Kind: KindControlCancel, RequestID: "req_1"}) // a second cancel: no second replied
	f.push(result("success", false))
	r.expect(s1 + idle)
}

func TestChildDiesWithPendingEmitsRepliedPerPending(t *testing.T) {
	r := newRig(t)
	r.busyTurn(s1)
	e1 := r.asked(s1, "req_1", "Bash", ls)
	e2 := r.asked(s1, "req_2", "Bash", ls)
	r.fake(s1).end()
	r.replied(s1, e1.PermissionID)
	r.replied(s1, e2.PermissionID)
	r.expect(s1+procExited, s1+idle)
	if ids := r.unresolved(); len(ids) != 0 {
		t.Fatalf("a dead child's asks are still listed: %v", ids)
	}
	if err := r.reply(s1, e1.PermissionID, provider.Once); !errors.Is(err, provider.ErrAlreadyResolved) {
		t.Fatalf("reply to a dead child's ask = %v", err)
	}

	t.Run("an idle child with an ask", func(t *testing.T) {
		r := newRig(t)
		r.busyTurn(s1)
		e := r.asked(s1, "req_1", "Bash", ls)
		r.fake(s1).push(result("success", false))
		r.expect(s1 + idle)
		r.fake(s1).end()
		r.replied(s1, e.PermissionID)
		eventually(t, "the child was forgotten", func() bool { return r.procCount() == 0 })
		r.busyTurn(s1) // no ProcessExited in between: nothing was in flight
	})
}

func TestUnresolvedPermissionsLiveChildrenOnly(t *testing.T) {
	r := newRig(t)
	r.busyTurn(s1)
	r.busyTurn(s2)
	e1 := r.asked(s1, "req_1", "Bash", ls)
	e2 := r.asked(s2, "req_1", "Bash", ls)
	if want := []string{e1.PermissionID, e2.PermissionID}; !slices.Equal(r.unresolved(), slices.Sorted(slices.Values(want))) {
		t.Fatalf("unresolved %v, want %v sorted", r.unresolved(), want)
	}
	r.fake(s2).end()
	r.replied(s2, e2.PermissionID)
	if got := r.unresolved(); !slices.Equal(got, []string{e1.PermissionID}) {
		t.Fatalf("unresolved %v, want only the live child's %q", got, e1.PermissionID)
	}
	if ids, _ := New(Config{}).UnresolvedPermissions(r.ctx); len(ids) != 0 {
		t.Fatalf("a restarted adapter lists %v", ids)
	}
}

func TestStatusBusyWhilePermissionPending(t *testing.T) {
	r := newRig(t)
	r.busyTurn(s1)
	e := r.asked(s1, "req_1", "Bash", ls)
	r.fake(s1).push(result("success", false)) // the run ends while the ask is still open
	r.expect(s1 + idle)
	if m := r.status(); m[s1] != "busy" {
		t.Fatalf("status = %v, want busy while a permission is pending", m)
	}
	if err := r.reply(s1, e.PermissionID, provider.Once); err != nil {
		t.Fatal(err)
	}
	r.expect(s1 + busy) // the answer reopens the ended turn (late.go)
	r.replied(s1, e.PermissionID)
	if m := r.status(); m[s1] != "busy" {
		t.Fatalf("status = %v after the reply, want busy until the reopened turn ends", m)
	}
	r.fake(s1).push(result("success", false))
	r.expect(s1 + idle)
	if m := r.status(); len(m) != 0 {
		t.Fatalf("status = %v after the reopened turn's result", m)
	}
}

func TestIdleReapSkippedWithPendingPermission(t *testing.T) {
	t.Run("an armed timer fires while an ask is pending", func(t *testing.T) {
		r := newRig(t)
		r.idleCycle(s1)
		stale := r.clk.pending(defaultIdleReap)[0].f
		r.fake(s1).push(ask("req_1", "Bash", ls))
		if ev := r.next(); ev.Type != provider.PermissionAsked {
			t.Fatalf("event = %+v", ev)
		}
		stale()
		if f := r.fake(s1); f.closes.Load() != 0 || f.killed() {
			t.Fatal("reaped a child that has a pending permission")
		}
	})
	t.Run("no timer while pending or reopened, one again after the reopened turn ends", func(t *testing.T) {
		r := newRig(t)
		r.a.lateWait = lateTestWait
		r.busyTurn(s1)
		e := r.asked(s1, "req_1", "Bash", ls)
		r.fake(s1).push(result("success", false))
		r.expect(s1 + idle)
		r.status() // returns once the result was fully handled
		if n := len(r.clk.pending(defaultIdleReap)); n != 0 {
			t.Fatalf("%d idle timers armed with a permission pending", n)
		}
		if err := r.reply(s1, e.PermissionID, provider.Once); err != nil {
			t.Fatal(err)
		}
		if n := len(r.clk.pending(defaultIdleReap)); n != 0 {
			t.Fatalf("%d idle timers while the answer's reopened turn runs, want 0", n)
		}
		r.expect(s1+busy, "permission.replied")
		r.fake(s1).push(result("success", false))
		r.expect(s1 + idle)
		r.status()
		if n := len(r.clk.pending(defaultIdleReap)); n != 1 {
			t.Fatalf("%d idle timers after the reopened turn ended, want 1", n)
		}
	})
}

func TestAskFloodRetiresChild(t *testing.T) {
	r := newRig(t) // nobody reads r.out: a stalled consumer
	r.prompt(s1, "go")
	f := r.fake(s1)
	for i := 0; i < maxQueuedEvents+10; i++ {
		f.push(ask(fmt.Sprintf("req_%d", i), "Bash", ls))
	}
	select {
	case <-f.dead:
	case <-time.After(guard):
		t.Fatal("a child flooding asks was never retired")
	}
	exited, replied := false, 0 // every ask is answered (replied) before the child's failure is announced
	for done := false; !done; {
		switch ev := r.next(); {
		case label(ev) == s1+procExited:
			exited = true
		case ev.Type == provider.PermissionReplied:
			if exited {
				t.Fatal("a replied came after ProcessExited")
			}
			replied++
		case label(ev) == s1+idle:
			done = true
		}
	}
	if replied == 0 || len(r.unresolved()) != 0 {
		t.Fatalf("replied %d, still unresolved %d", replied, len(r.unresolved()))
	}
}
