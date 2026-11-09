package claude

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"tsukuru/node/internal/provider"
	"tsukuru/node/internal/provider/claude/ccstub"
)

// connectedLog is connected plus the path of the stub's log.
func connectedLog(t *testing.T, sc ccstub.Script) (*Adapter, <-chan provider.Event, string) {
	t.Helper()
	requireTreeOwnership(t)
	bin, logPath := stubBin(t, sc)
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
	return a, ch, logPath
}

// A real child starts in the folder with no --resume, receives the prompt on stdin, and the
// session id comes from its system/init; its result makes the session idle.
func TestStubCreateSession(t *testing.T) {
	const sid = "33333333-2222-4333-8444-555555555555"
	a, ch, logPath := connectedLog(t, ccstub.Script{Steps: []ccstub.Step{
		ccstub.Expect(ccstub.ExpectUser),
		ccstub.Emit(ccstub.Init(sid), ccstub.Assistant("done"), ccstub.Result(sid, "done")),
		ccstub.Hang(),
	}})
	dir := t.TempDir()
	id, err := a.CreateSession(context.Background(), dir, "build it")
	if err != nil || id != sid {
		t.Fatalf("CreateSession = %q, %v; want %s", id, err, sid)
	}
	if got := []string{label(nextOf(t, ch)), label(nextOf(t, ch))}; !slices.Equal(got, []string{sid + busy, sid + idle}) {
		t.Fatalf("events = %v", got)
	}
	lg := readLog(t, logPath)
	if slices.Contains(lg.Args, "--resume") || indexOf(lg.Args, "--permission-prompt-tool") < 0 {
		t.Fatalf("argv = %q, want a new session with the stdio permission tool", lg.Args)
	}
	if lg.Dir != dir {
		t.Fatalf("child ran in %q, want %q", lg.Dir, dir)
	}
	if len(lg.Stdin) != 1 {
		t.Fatalf("stdin = %q, want the one prompt frame", lg.Stdin)
	}
}

// A permission request the CLI sends before init is delivered under the new id once init
// arrives. Whether the real CLI can do this is unverified; this pins that it is handled.
func TestStubCreateSessionAskBeforeInit(t *testing.T) {
	const sid = "44444444-2222-4333-8444-555555555555"
	a, ch, _ := connectedLog(t, ccstub.Script{Steps: []ccstub.Step{
		ccstub.Expect(ccstub.ExpectUser),
		ccstub.Emit(ccstub.Ask("req-0001", "Bash", "toolu_1", map[string]any{"command": "ls"}), ccstub.Init(sid)),
		ccstub.Hang(),
	}})
	id, err := a.CreateSession(context.Background(), t.TempDir(), "x")
	if err != nil || id != sid {
		t.Fatalf("CreateSession = %q, %v", id, err)
	}
	if ev := nextOf(t, ch); label(ev) != sid+busy {
		t.Fatalf("first event %q, want busy", label(ev))
	}
	if ev := nextOf(t, ch); ev.Type != provider.PermissionAsked || ev.SessionID != sid {
		t.Fatalf("second event %+v, want the early ask under %s", ev, sid)
	}
}

// A CLI that asks before init and then waits for the answer never reports an id: the wait
// ends at its bound, the child tree is killed, and nothing is announced.
func TestStubCreateSessionAskWithoutInit(t *testing.T) {
	a, ch, _ := connectedLog(t, ccstub.Script{Steps: []ccstub.Step{
		ccstub.Expect(ccstub.ExpectUser),
		ccstub.Emit(ccstub.Ask("req-0001", "Bash", "toolu_1", map[string]any{"command": "ls"})),
		ccstub.Hang(),
	}})
	a.initWait = 300 * time.Millisecond
	id, err := a.CreateSession(context.Background(), t.TempDir(), "x")
	if id != "" || !errors.Is(err, errNoInit) {
		t.Fatalf("CreateSession = %q, %v; want errNoInit", id, err)
	}
	stays(t, ch, "an event was emitted for a session that never started")
	if n := len(a.procs); n != 0 {
		t.Fatalf("%d children registered, want none", n)
	}
}
