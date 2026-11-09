package claude

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tsukuru/node/internal/provider"
	"tsukuru/node/internal/provider/claude/ccstub"
)

const guard = 15 * time.Second // upper bound for "must not hang"; never an assertion on timing

// fakeSess is a scripted ccSession: the test pushes decoded messages into msgs.
type fakeSess struct {
	msgs chan Message // what the test pushes; never closed
	out  chan Message // recv(): closed when the child ends or its stdout is closed
	dead chan struct{}
	once sync.Once
	eof  chan struct{} // closed by closeOut: stdout ends while the process lives
	eofO sync.Once

	// Exit behaviour: exitOnClose ends the child when its stdin closes; hold, when
	// set, keeps wait() blocked after the child ended until the test closes it.
	exitOnClose bool
	hold        chan struct{}
	code        int
	closes      atomic.Int32 // closeInput calls
	kills       atomic.Int32 // kill calls
	waited      atomic.Bool  // wait() returned

	mu        sync.Mutex
	sent      []string
	sendErr   error
	answered  []answered
	answerErr error
	gate      chan struct{} // when set, answer blocks until it is closed
	entered   atomic.Int32  // answer calls that started

	interruptErr error    // interrupt fails with it
	interrupts   int      // interrupt calls
	order        []string // "answer" and "interrupt", in the order they were written
}

// answered is one control response the adapter wrote to the child.
type answered struct {
	requestID string
	d         decision
}

func newFake(sendErr error) *fakeSess {
	f := &fakeSess{msgs: make(chan Message, 16), out: make(chan Message), dead: make(chan struct{}),
		eof: make(chan struct{}), sendErr: sendErr}
	go func() {
		defer close(f.out)
		for {
			select {
			case m := <-f.msgs:
				select {
				case f.out <- m:
				case <-f.dead:
					return
				case <-f.eof:
					return
				}
			case <-f.dead:
				return
			case <-f.eof:
				return
			}
		}
	}()
	return f
}

// end makes the child exit by itself; closeOut ends only its stdout.
func (f *fakeSess) end()      { f.once.Do(func() { close(f.dead) }) }
func (f *fakeSess) closeOut() { f.eofO.Do(func() { close(f.eof) }) }

// push delivers m unless the child was killed meanwhile (then it is dropped).
func (f *fakeSess) push(m Message) {
	select {
	case f.msgs <- m:
	case <-f.dead:
	}
}

func (f *fakeSess) sendUser(_ context.Context, text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.sendErr != nil {
		return f.sendErr
	}
	f.sent = append(f.sent, text)
	return nil
}
func (f *fakeSess) answer(_ context.Context, requestID string, d decision) error {
	f.entered.Add(1)
	if f.gate != nil {
		<-f.gate
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.answerErr != nil {
		return f.answerErr
	}
	f.answered = append(f.answered, answered{requestID, d})
	f.order = append(f.order, "answer")
	return nil
}
func (f *fakeSess) interrupt(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.interrupts++
	f.order = append(f.order, "interrupt")
	return f.interruptErr
}
func (f *fakeSess) interruptCount() int { f.mu.Lock(); defer f.mu.Unlock(); return f.interrupts }
func (f *fakeSess) writes() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.order...)
}
func (f *fakeSess) setAnswerErr(err error) { f.mu.Lock(); f.answerErr = err; f.mu.Unlock() }
func (f *fakeSess) answers() []answered {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]answered(nil), f.answered...)
}
func (f *fakeSess) recv() <-chan Message { return f.out }
func (f *fakeSess) closeInput() {
	f.closes.Add(1)
	if f.exitOnClose {
		f.end()
	}
}
func (f *fakeSess) kill() { f.kills.Add(1); f.end() }
func (f *fakeSess) wait() int {
	<-f.dead
	if f.hold != nil {
		<-f.hold
	}
	f.waited.Store(true)
	return f.code
}
func (f *fakeSess) killed() bool { return f.kills.Load() > 0 }
func (f *fakeSess) ended() bool  { return f.waited.Load() } // wait() has returned
func (f *fakeSess) texts() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.sent...)
}

// rig is an Adapter whose children are fakeSess values.
type rig struct {
	t   *testing.T
	a   *Adapter
	out <-chan provider.Event
	ctx context.Context

	mu       sync.Mutex
	spawns   []spawnConfig
	sessions map[string]*fakeSess
	all      []*fakeSess // every child ever spawned, in order
	sendErr  error
	sendFor  func(spawn int) error        // optional: the write error of the nth child (1-based)
	setup    func(spawn int, f *fakeSess) // optional: shape the nth child (1-based) before it runs
	overlap  bool                         // a child was spawned while an earlier one of its session still ran
	clk      *clock
	cancel   context.CancelFunc
}

func newRig(t *testing.T) *rig {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	r := &rig{t: t, ctx: ctx, cancel: cancel, a: New(Config{}), sessions: map[string]*fakeSess{}, clk: &clock{}}
	r.a.afterFunc = r.clk.afterFunc // no timer ever fires on its own
	r.a.bin = "claude-test"
	r.a.locate = func(context.Context, string) (string, error) { return "dir", nil }
	r.a.newSession = func(cfg spawnConfig) (ccSession, error) {
		r.mu.Lock()
		defer r.mu.Unlock()
		f := newFake(r.sendErr)
		for _, prev := range r.all {
			if prev == r.sessions[cfg.SessionID] && !prev.ended() {
				r.overlap = true
			}
		}
		r.spawns = append(r.spawns, cfg)
		if r.sendFor != nil {
			f.sendErr = r.sendFor(len(r.spawns))
		}
		if r.setup != nil {
			r.setup(len(r.spawns), f)
		}
		r.sessions[cfg.SessionID] = f
		r.all = append(r.all, f)
		return f, nil
	}
	r.out = r.a.start(ctx)
	t.Cleanup(func() {
		cancel()
		r.mu.Lock()
		defer r.mu.Unlock()
		for _, f := range r.all {
			f.kill()
			if f.hold != nil {
				select {
				case <-f.hold:
				default:
					close(f.hold)
				}
			}
		}
	})
	return r
}

func (r *rig) spawned() int { r.mu.Lock(); defer r.mu.Unlock(); return len(r.spawns) }

func (r *rig) fake(sid string) *fakeSess { r.mu.Lock(); defer r.mu.Unlock(); return r.sessions[sid] }

func (r *rig) prompt(sid, text string) {
	r.t.Helper()
	if err := r.a.SendPrompt(r.ctx, sid, text); err != nil {
		r.t.Fatalf("SendPrompt(%s): %v", sid, err)
	}
}

func (r *rig) next() provider.Event {
	r.t.Helper()
	select {
	case ev := <-r.out:
		return ev
	case <-time.After(guard):
		r.t.Fatal("no event")
		return provider.Event{}
	}
}

// expect reads len(want) events and compares their labels.
func (r *rig) expect(want ...string) {
	r.t.Helper()
	var got []string
	for range want {
		got = append(got, label(r.next()))
	}
	if !reflect.DeepEqual(got, want) {
		r.t.Fatalf("events = %v, want %v", got, want)
	}
}

func (r *rig) status() map[string]string {
	m, _ := r.a.SessionStatusMap(r.ctx)
	return m
}

func label(ev provider.Event) string {
	switch ev.Type {
	case provider.SessionStatus:
		var r struct{ Status struct{ Type string } }
		_ = json.Unmarshal(ev.Raw, &r)
		return ev.SessionID + " " + r.Status.Type
	case provider.SessionError:
		var r struct{ Error struct{ Name string } }
		_ = json.Unmarshal(ev.Raw, &r)
		return ev.SessionID + " error:" + r.Error.Name
	}
	return ev.Type
}

func result(subtype string, isErr bool) Message {
	return Message{Kind: KindResult, Type: "result", Subtype: subtype, IsError: isErr, Result: "SECRET-RESULT-TEXT"}
}

const (
	s1   = "11111111-2222-4333-8444-555555555551"
	s2   = "11111111-2222-4333-8444-555555555552"
	busy = " busy"
	idle = " idle"
)

func TestSendPromptIdleSpawnsAndEmitsBusy(t *testing.T) {
	r := newRig(t)
	r.prompt(s1, "hello")
	if cfg := r.spawns[0]; r.spawned() != 1 || cfg.SessionID != s1 || cfg.Dir != "dir" || cfg.Bin != "claude-test" {
		t.Fatalf("spawns = %+v", r.spawns)
	}
	if got := r.fake(s1).texts(); !reflect.DeepEqual(got, []string{"hello"}) {
		t.Fatalf("stdin got %q", got)
	}
	r.expect(s1 + busy)
}

func TestSendPromptBusyQueuesNoError(t *testing.T) {
	r := newRig(t)
	r.prompt(s1, "one")
	r.prompt(s1, "two") // the first run is still in flight: queued, not refused
	if got := r.fake(s1).texts(); !reflect.DeepEqual(got, []string{"one", "two"}) {
		t.Fatalf("stdin got %q", got)
	}
	r.fake(s1).msgs <- result("success", false)
	r.fake(s1).msgs <- result("success", false)
	r.expect(s1+busy, s1+idle) // a second prompt must not emit a second busy
}

func TestSendPromptReusesLiveChild(t *testing.T) {
	r := newRig(t)
	r.prompt(s1, "one")
	r.fake(s1).msgs <- result("success", false)
	r.expect(s1+busy, s1+idle)
	r.prompt(s1, "two")
	if got := r.fake(s1).texts(); r.spawned() != 1 || !reflect.DeepEqual(got, []string{"one", "two"}) {
		t.Fatalf("spawned %d, stdin %q", r.spawned(), got)
	}
	r.expect(s1 + busy)
}

func TestSendPromptUnknownSessionNoSpawn(t *testing.T) {
	r := newRig(t)
	useScan(r, t.TempDir()) // a config dir without transcripts
	if err := r.a.SendPrompt(r.ctx, s1, "x"); !errors.Is(err, provider.ErrSessionNotFound) || r.spawned() != 0 {
		t.Fatalf("err = %v, spawned %d; want ErrSessionNotFound and no spawn", err, r.spawned())
	}
	r.a.bin = "" // not connected: refused before any lookup or spawn
	if err := r.a.SendPrompt(r.ctx, s1, "x"); !errors.Is(err, errNotConnected) || r.spawned() != 0 {
		t.Fatalf("err = %v, spawned %d; want errNotConnected and no spawn", err, r.spawned())
	}
}

func TestSendPromptWriteFailureEmitsBusyThenIdle(t *testing.T) {
	r := newRig(t)
	r.sendErr = errors.New("write failed")
	if err := r.a.SendPrompt(r.ctx, s1, "secret prompt"); err == nil || strings.Contains(err.Error(), "secret prompt") {
		t.Fatalf("err = %v", err)
	}
	r.expect(s1+busy, s1+idle)
	if m := r.status(); len(m) != 0 {
		t.Fatalf("a failed prompt left the status %v", m)
	}
}

func TestResultSuccessEmitsIdle(t *testing.T) {
	r := newRig(t)
	r.prompt(s1, "x")
	r.fake(s1).msgs <- result("success", false)
	r.expect(s1+busy, s1+idle)
}

func TestResultErrorSubtypeEmitsSessionErrorThenIdle(t *testing.T) {
	r := newRig(t)
	r.prompt(s1, "x")
	r.fake(s1).msgs <- result("error_during_execution", true)
	r.expect(s1+busy, s1+" error:error_during_execution", s1+idle)
}

func TestResultIsErrorWithoutSubtypeUsesClaudeError(t *testing.T) {
	for _, tc := range []struct{ name, subtype string }{
		{"api error is subtype success", "success"},
		{"no subtype", ""},
		{"hostile subtype", "error_x\"}<script>"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			r.prompt(s1, "x")
			r.fake(s1).msgs <- result(tc.subtype, true)
			r.expect(s1 + busy)
			ev := r.next()
			var raw struct {
				Error struct {
					Name string
					Data struct{ Message string }
				}
			}
			if err := json.Unmarshal(ev.Raw, &raw); err != nil || ev.Type != provider.SessionError {
				t.Fatalf("event = %+v", ev)
			}
			if raw.Error.Name != "ClaudeError" || raw.Error.Data.Message == "" || strings.Contains(string(ev.Raw), "SECRET-RESULT-TEXT") {
				t.Fatalf("Raw = %s", ev.Raw)
			}
			r.expect(s1 + idle)
		})
	}
}

func TestQueuedPromptsOneResultEach(t *testing.T) {
	r := newRig(t)
	r.prompt(s1, "one")
	r.prompt(s1, "two")
	f := r.fake(s1)
	f.msgs <- Message{Kind: KindSystemInit} // system/init repeats per turn: a header, never a new process
	f.msgs <- result("error_max_turns", true)
	r.expect(s1+busy, s1+" error:error_max_turns")
	if m := r.status(); m[s1] != "busy" { // the second prompt is still in flight: no idle yet
		t.Fatalf("status after the first of two results = %v, want busy", m)
	}
	f.msgs <- Message{Kind: KindSystemInit}
	f.msgs <- result("success", false)
	r.expect(s1 + idle)
	if e, _ := r.a.SessionErrors(r.ctx, []string{s1}); len(r.status()) != 0 || len(e) != 0 || r.spawned() != 1 {
		t.Fatalf("after both results: status %v, errors %v, spawned %d", r.status(), e, r.spawned())
	}
}

func TestSessionStatusMapBusyOnlyAndSessionErrorsNewestUntilBusy(t *testing.T) {
	r := newRig(t)
	r.prompt(s1, "x")
	r.prompt(s2, "y")
	r.expect(s1+busy, s2+busy)
	if m := r.status(); !reflect.DeepEqual(m, map[string]string{s1: "busy", s2: "busy"}) {
		t.Fatalf("status = %v", m)
	}
	r.fake(s1).msgs <- result("error_max_turns", true)
	r.expect(s1+" error:error_max_turns", s1+idle)
	if m := r.status(); !reflect.DeepEqual(m, map[string]string{s2: "busy"}) {
		t.Fatalf("an idle session must be absent: %v", m)
	}
	errs, _ := r.a.SessionErrors(r.ctx, []string{s1, s2})
	if len(errs) != 1 || !strings.Contains(string(errs[s1]), `"error_max_turns"`) {
		t.Fatalf("SessionErrors = %v", errs)
	}
	r.prompt(s1, "again") // busy again: the old error is gone
	r.expect(s1 + busy)
	if e, _ := r.a.SessionErrors(r.ctx, []string{s1}); len(e) != 0 {
		t.Fatalf("SessionErrors after busy = %v, want none", e)
	}
}

func TestEventOrderPreservedThroughPump(t *testing.T) {
	const n = 1000
	p := newPump()
	for i := 0; i < n; i++ { // all queued before anyone reads
		p.emit(provider.Event{Type: "t", PermissionID: strconv.Itoa(i)})
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	out := make(chan provider.Event)
	go p.run(ctx, out)
	for i := 0; i < n; i++ {
		select {
		case ev := <-out:
			if ev.PermissionID != strconv.Itoa(i) {
				t.Fatalf("event %d arrived as %s", i, ev.PermissionID)
			}
		case <-time.After(guard):
			t.Fatalf("stuck at event %d", i)
		}
	}
}

func TestPumpNeverBlocksSendPromptWhenOutUndrained(t *testing.T) {
	r := newRig(t) // nobody reads r.out
	sid := func(i int) string { return fmt.Sprintf("11111111-2222-4333-8444-%012d", i) }
	done := make(chan error, 1)
	go func() {
		for i := 0; i < 50; i++ {
			if err := r.a.SendPrompt(r.ctx, sid(i), "x"); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(guard):
		t.Fatal("SendPrompt blocked while the event consumer was stalled")
	}
	for i := 0; i < 50; i++ { // everything is delivered later, in order
		r.expect(sid(i) + busy)
	}
}

func TestClaudeCapabilitiesConstant(t *testing.T) {
	want := provider.Capabilities{StartSession: true, Transcripts: true, QueuedPrompts: true, Usage: true}
	for name, a := range map[string]*Adapter{"before Connect": New(Config{}), "after start": newRig(t).a} {
		if got := a.Capabilities(); got != want {
			t.Fatalf("%s: %+v, want %+v", name, got, want)
		}
	}
}

// connectRig scripts the env and PATH lookup; its session seam records spawns and
// delegates to the real stdio session.
func connectRig(t *testing.T, env map[string]string, look func(string) (string, error)) (*Adapter, *[]spawnConfig) {
	t.Helper()
	a := New(Config{})
	a.getenv = func(k string) string { return env[k] }
	a.lookPath = look
	a.locate = func(context.Context, string) (string, error) { return t.TempDir(), nil }
	spawned := &[]spawnConfig{}
	a.newSession = func(cfg spawnConfig) (ccSession, error) {
		*spawned = append(*spawned, cfg)
		return newStdio(cfg)
	}
	return a, spawned
}

var noPath = func(string) (string, error) { return "", errors.New("not found") }

func TestConnectRefusalReturnsNoChannelNoSpawn(t *testing.T) {
	t.Run("npm shim refused before any probe", func(t *testing.T) {
		bin, logPath := stubBin(t, ccstub.Script{})
		a, spawned := connectRig(t, map[string]string{"TSUKURU_CLAUDE_BIN": bin + ".cmd"}, noPath)
		ch, err := a.Connect(context.Background())
		if ch != nil || !errors.Is(err, errShim) || len(*spawned) != 0 {
			t.Fatalf("Connect = %v, %v; spawned %d", ch, err, len(*spawned))
		}
		// The Router reports it as "not supported on this system"; its text is unchanged.
		if !errors.Is(err, errors.ErrUnsupported) || errors.Is(err, provider.ErrUnsupportedVersion) || !strings.Contains(err.Error(), "claude.cmd") {
			t.Errorf("Connect = %v; want ErrUnsupported only, with the shim text", err)
		}
		if _, statErr := os.Stat(logPath); statErr == nil {
			t.Fatal("a process ran although the binary is a shim")
		}
	})
	for _, v := range []string{"2.1.309 (Claude Code)", "3.0.0 (Claude Code)", "no version here"} {
		t.Run("version "+v, func(t *testing.T) {
			bin, _ := stubBin(t, ccstub.Script{Version: v})
			a, spawned := connectRig(t, map[string]string{"TSUKURU_CLAUDE_BIN": bin}, noPath)
			ch, err := a.Connect(context.Background())
			if ch != nil || !errors.Is(err, errVersion) || len(*spawned) != 0 {
				t.Fatalf("Connect = %v, %v; spawned %d", ch, err, len(*spawned))
			}
			// The Router reports it as "unsupported version"; its text is unchanged.
			if !errors.Is(err, provider.ErrUnsupportedVersion) || errors.Is(err, errors.ErrUnsupported) ||
				err.Error() != "Claude Code version not supported; Tsukuru needs >= 2.1.310, < 3.0.0 (check TSUKURU_CLAUDE_BIN)" {
				t.Errorf("Connect = %v; want ErrUnsupportedVersion only, with the version text", err)
			}
		})
	}
}

func TestConnectUsesVersionGateAndBinResolution(t *testing.T) {
	requireTreeOwnership(t)
	script := ccstub.Script{Steps: []ccstub.Step{
		ccstub.Expect(ccstub.ExpectUser),
		ccstub.Emit(ccstub.Init(sidA), ccstub.Assistant("ok"), ccstub.Result(sidA, "ok")),
		ccstub.Hang(),
	}}
	for name, viaEnv := range map[string]bool{"TSUKURU_CLAUDE_BIN wins": true, "PATH lookup when unset": false} {
		t.Run(name, func(t *testing.T) {
			bin, _ := stubBin(t, script)
			env, look := map[string]string{}, noPath
			if viaEnv {
				env["TSUKURU_CLAUDE_BIN"] = bin
			} else {
				look = func(string) (string, error) { return bin, nil }
			}
			a, spawned := connectRig(t, env, look)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			ch, err := a.Connect(ctx)
			if err != nil || ch == nil {
				t.Fatalf("Connect = %v, %v", ch, err)
			}
			t.Cleanup(func() {
				a.mu.Lock()
				defer a.mu.Unlock()
				for _, p := range a.procs {
					p.s.kill()
				}
			})
			if err := a.SendPrompt(ctx, sidA, "hello"); err != nil {
				t.Fatalf("SendPrompt: %v", err)
			}
			for _, want := range []string{sidA + busy, sidA + idle} {
				select {
				case ev := <-ch:
					if label(ev) != want {
						t.Fatalf("event %q, want %q", label(ev), want)
					}
				case <-time.After(guard):
					t.Fatalf("no %q event", want)
				}
			}
			if len(*spawned) != 1 || (*spawned)[0].Bin != bin {
				t.Fatalf("spawned %+v, want one child of %q", *spawned, bin)
			}
		})
	}
}
