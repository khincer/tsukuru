package claude

import (
	"bytes"
	"context"
	"errors"
	"log"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"tsukuru/node/internal/provider"
	"tsukuru/node/internal/provider/claude/ccstub"
)

const procExited = " error:ProcessExited"

// connected runs a real ccstub child through Connect and returns the event channel.
func connected(t *testing.T, sc ccstub.Script) (*Adapter, <-chan provider.Event) {
	t.Helper()
	requireTreeOwnership(t)
	bin, _ := stubBin(t, sc)
	a, _ := connectRig(t, map[string]string{"TSUKURU_CLAUDE_BIN": bin}, noPath)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	ch, err := a.Connect(ctx)
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	t.Cleanup(func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		for _, p := range a.procs {
			p.s.kill()
		}
	})
	return a, ch
}

func nextOf(t *testing.T, ch <-chan provider.Event) provider.Event {
	t.Helper()
	select {
	case ev, ok := <-ch:
		if !ok {
			t.Fatal("event channel closed")
		}
		return ev
	case <-time.After(guard):
		t.Fatal("no event")
		return provider.Event{}
	}
}

func TestStreamEventNeverEnqueued(t *testing.T) {
	r := newRig(t)
	r.prompt(s1, "x")
	r.expect(s1 + busy)
	f := r.fake(s1)
	for i := 0; i < 2*maxQueuedEvents; i++ { // far more than the soft cap
		for _, k := range []Kind{KindStreamEvent, KindAssistant, KindUser, KindSystem, KindRateLimit} {
			f.push(Message{Kind: k})
		}
	}
	f.push(result("success", false))
	r.expect(s1 + idle) // nothing leaked in front of it
	if n := r.a.pump.size(); n != 0 || r.spawned() != 1 || f.killed() {
		t.Fatalf("queue %d, spawned %d, killed %v: the flood must not touch the queue or the child", n, r.spawned(), f.killed())
	}
}

func TestQueueSoftCapRetiresFloodingChild(t *testing.T) {
	r := newRig(t) // nobody reads r.out: a stalled consumer
	const flood = maxQueuedEvents + 50
	for i := 0; i < flood; i++ {
		r.prompt(s1, "x")
	}
	r.prompt(s2, "other")
	f1, f2 := r.fake(s1), r.fake(s2)
	for i := 0; i < flood; i++ { // each failed run queues one session.error
		f1.push(result("error_max_turns", true))
	}
	select {
	case <-f1.dead:
	case <-time.After(guard):
		t.Fatal("the flooding child was never retired")
	}
	if len(r.status()) != 1 || r.status()[s2] != "busy" {
		t.Fatalf("status = %v: only the flooder is retired", r.status())
	}
	if f2.killed() {
		t.Fatal("the other session's child was killed")
	}
	// Drain everything: the flooder ends with exactly one ProcessExited and one idle.
	var exited, idles, errs int
	for {
		ev := r.next()
		switch label(ev) {
		case s1 + procExited:
			exited++
		case s1 + idle:
			idles++
		case s1 + " error:error_max_turns":
			errs++
		}
		if idles == 1 {
			break
		}
	}
	if exited != 1 || errs >= flood {
		t.Fatalf("ProcessExited %d, run errors %d (flood %d)", exited, errs, flood)
	}
	// Its further events are dropped, the other session still works.
	f1.push(result("error_max_turns", true))
	f2.push(result("success", false))
	for {
		l := label(r.next())
		if l == s2+idle {
			break
		}
		if strings.HasPrefix(l, s1) {
			t.Fatalf("event %q from the retired child", l)
		}
	}
	if m := r.status(); len(m) != 0 {
		t.Fatalf("status = %v", m)
	}
}

func TestProcessCrashMidTurnEmitsProcessExitedThenIdle(t *testing.T) {
	a, ch := connected(t, ccstub.Script{Steps: []ccstub.Step{
		ccstub.Expect(ccstub.ExpectUser),
		ccstub.Emit(ccstub.Init(sidA), ccstub.Assistant("working")),
		ccstub.Exit(3),
	}})
	if err := a.SendPrompt(context.Background(), sidA, "go"); err != nil {
		t.Fatal(err)
	}
	if got := label(nextOf(t, ch)); got != sidA+busy {
		t.Fatalf("first event %q", got)
	}
	ev := nextOf(t, ch)
	if label(ev) != sidA+procExited || !strings.Contains(string(ev.Raw), `"message":"the Claude process ended (exit code 3)"`) {
		t.Fatalf("event %q Raw %s", label(ev), ev.Raw)
	}
	if got := label(nextOf(t, ch)); got != sidA+idle {
		t.Fatalf("after the crash: %q, want idle", got)
	}
	if errs, _ := a.SessionErrors(context.Background(), []string{sidA}); len(errs) != 1 || len(a.procs) != 0 {
		t.Fatalf("errors %v, procs %d: the crash is the session's newest error and the child is forgotten", errs, len(a.procs))
	}
}

func TestEOFMidTurnSessionErrorThenIdle(t *testing.T) {
	a, ch := connected(t, ccstub.Script{Steps: []ccstub.Step{
		ccstub.Expect(ccstub.ExpectUser),
		ccstub.Emit(ccstub.Init(sidA), ccstub.Malformed()), // a torn line, then stdout ends
		ccstub.Exit(0),
	}})
	if err := a.SendPrompt(context.Background(), sidA, "go"); err != nil {
		t.Fatal(err)
	}
	var got []string
	for i := 0; i < 3; i++ {
		got = append(got, label(nextOf(t, ch)))
	}
	if want := []string{sidA + busy, sidA + procExited, sidA + idle}; strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("events = %v, want %v", got, want)
	}
	// An idle child that ends is not a failure: no event.
	if m, _ := a.SessionStatusMap(context.Background()); len(m) != 0 {
		t.Fatalf("status = %v", m)
	}
}

func TestIdleChildEndingEmitsNothing(t *testing.T) {
	r := newRig(t)
	r.prompt(s1, "x")
	r.fake(s1).push(result("success", false))
	r.expect(s1+busy, s1+idle)
	r.fake(s1).kill()
	r.a.waitForgotten(t, s1)
	r.prompt(s2, "y") // anything queued by the first child's end would come before this
	r.expect(s2 + busy)
}

func TestDeadPipeRespawnsOnceThenFixedError(t *testing.T) {
	t.Run("first child dead, the respawn works", func(t *testing.T) {
		r := newRig(t)
		r.sendFor = func(n int) error {
			if n == 1 {
				return errPipeClosed
			}
			return nil
		}
		r.prompt(s1, "again")
		if r.spawned() != 2 || !r.all[0].killed() {
			t.Fatalf("spawned %d, first killed %v", r.spawned(), r.all[0].killed())
		}
		if got := r.all[1].texts(); len(got) != 1 || got[0] != "again" {
			t.Fatalf("the respawned child got %q", got)
		}
		r.expect(s1+busy, s1+idle, s1+busy) // the dead attempt is taken back, then the retry is busy
		r.all[1].push(result("success", false))
		r.expect(s1 + idle)
	})
	t.Run("second failure returns the fixed error", func(t *testing.T) {
		r := newRig(t)
		r.sendFor = func(int) error { return errPipeClosed }
		err := r.a.SendPrompt(r.ctx, s1, "PROMPT-CANARY")
		if err == nil || err.Error() != "the Claude process could not be reached" {
			t.Fatalf("err = %v", err)
		}
		if r.spawned() != 2 {
			t.Fatalf("spawned %d, want exactly one respawn", r.spawned())
		}
		r.expect(s1+busy, s1+idle, s1+busy, s1+idle)
		if m := r.status(); len(m) != 0 {
			t.Fatalf("status = %v", m)
		}
	})
	t.Run("a timeout is not a dead pipe", func(t *testing.T) {
		r := newRig(t)
		r.sendErr = errWriteTimeout
		if err := r.a.SendPrompt(r.ctx, s1, "x"); !errors.Is(err, errWriteTimeout) || r.spawned() != 1 {
			t.Fatalf("err = %v, spawned %d", err, r.spawned())
		}
	})
}

func TestNoSecretInEventsOrErrors(t *testing.T) {
	const key, token = "sk-ant-ENVSECRET-1234", "ghp_STDERRTOKEN5678"
	t.Setenv("ANTHROPIC_API_KEY", key)
	var seen strings.Builder
	for _, steps := range [][]ccstub.Step{
		{ccstub.Emit(ccstub.Init(sidA), ccstub.Assistant(token)), ccstub.Exit(2)},                                // a crash
		{ccstub.Emit(ccstub.Init(sidA), ccstub.ResultErr(sidA, "error_during_execution", token)), ccstub.Hang()}, // a failed run
	} {
		a, ch := connected(t, ccstub.Script{Steps: append([]ccstub.Step{ccstub.Expect(ccstub.ExpectUser)}, steps...)})
		if err := a.SendPrompt(context.Background(), sidA, "go"); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 3; i++ { // busy, session.error, idle
			ev := nextOf(t, ch)
			seen.WriteString(label(ev) + string(ev.Raw))
		}
		errs, _ := a.SessionErrors(context.Background(), []string{sidA})
		for _, raw := range errs {
			seen.Write(raw)
		}
	}
	// A dead pipe error carries neither value either.
	r := newRig(t)
	r.sendFor = func(int) error { return errPipeClosed }
	err := r.a.SendPrompt(r.ctx, s1, token)
	seen.WriteString(err.Error())
	for _, secret := range []string{key, token} {
		if strings.Contains(seen.String(), secret) {
			t.Fatalf("%q leaked into %q", secret, seen.String())
		}
	}
}

func TestPromptTextNeverLoggedOrInErrors(t *testing.T) {
	const canary = "PROMPT-CANARY-9f3a"
	var logs bytes.Buffer
	log.SetOutput(&logs)
	defer log.SetOutput(os.Stderr)
	var all strings.Builder
	for _, send := range []error{errPipeClosed, errWriteTimeout, errors.New("boom")} {
		r := newRig(t)
		r.sendErr = send
		err := r.a.SendPrompt(r.ctx, s1, canary)
		all.WriteString(err.Error())
		n := 2 // busy, idle; a dead pipe is retried once: twice that
		if send == errPipeClosed {
			n = 4
		}
		for i := 0; i < n; i++ {
			all.WriteString(string(r.next().Raw))
		}
	}
	if strings.Contains(all.String(), canary) || strings.Contains(logs.String(), canary) {
		t.Fatalf("the prompt text leaked: %q / log %q", all.String(), logs.String())
	}
}

// waitForgotten blocks until the adapter has dropped the child of sid.
func (a *Adapter) waitForgotten(t *testing.T, sid string) {
	t.Helper()
	deadline := time.After(guard)
	for {
		a.mu.Lock()
		_, live := a.procs[sid]
		a.mu.Unlock()
		if !live {
			return
		}
		select {
		case <-deadline:
			t.Fatal("the ended child was never forgotten")
		default:
			runtime.Gosched()
		}
	}
}
