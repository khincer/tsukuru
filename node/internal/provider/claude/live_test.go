package claude

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"runtime"
	"testing"
	"time"

	"tsukuru/node/internal/provider"
)

// Live tests drive the REAL Claude Code CLI. They are user-owned: nothing runs them
// unless the user opts in, and CI never does.
//
// Run (PowerShell, workdir node):
//
//	$env:TSUKURU_CLAUDE_LIVE='1'; $env:TSUKURU_CLAUDE_LIVE_SESSION='<uuid>'
//	go test -count=1 -v ./internal/provider/claude -run Live
//
// TSUKURU_CLAUDE_LIVE_SESSION is the UUID of an existing, disposable Claude Code
// session (one you can afford to append a few turns to; it needs a transcript on
// disk). The binary is TSUKURU_CLAUDE_BIN or the first `claude` on PATH, and must
// satisfy the supported version range. The tests append a few harmless turns to
// that session: the prompts only ask for the word "ok" and for two `touch` commands
// (the approved one leaves tsukuru-live-ok.txt in the session's directory).
//
// Hygiene: no failure message carries an env value, a prompt, transcript text, an
// event payload or the child's stderr; every message is fixed text.
//
// Manual step (not automated: it needs a second, interactive process). Concurrent
// terminal resume: while TestLiveApproveBash is paused on its permission (add a
// pause locally if needed), run `claude --resume <uuid>` in a terminal on the same
// session and send a prompt there. Both processes append to the same transcript
// file (live check L17); confirm Tsukuru's session still answers its approval and
// the terminal turn is readable through Messages afterwards.

const (
	liveEnv        = "TSUKURU_CLAUDE_LIVE"
	liveSessionEnv = "TSUKURU_CLAUDE_LIVE_SESSION"
	liveTimeout    = 3 * time.Minute
	liveSampleSID  = "123e4567-e89b-12d3-a456-426614174000"
)

// liveGate skips unless the user opted in with a valid session id, and returns that
// id. The env gate comes first, so that without it nothing else is looked at.
func liveGate(t *testing.T) string {
	t.Helper()
	if os.Getenv(liveEnv) != "1" {
		t.Skip("live test skipped: set TSUKURU_CLAUDE_LIVE=1 to run it against the real Claude CLI")
	}
	sid := os.Getenv(liveSessionEnv)
	if !uuidRe.MatchString(sid) {
		t.Skip("live test skipped: set TSUKURU_CLAUDE_LIVE_SESSION to the UUID of an existing Claude Code session")
	}
	requireTreeOwnership(t)
	return sid
}

type liveRig struct {
	a   *Adapter
	ch  <-chan provider.Event
	sid string
}

func newLiveRig(t *testing.T) *liveRig {
	t.Helper()
	sid := liveGate(t)
	a := New(Config{})
	ctx, cancel := context.WithCancel(context.Background())
	ch, err := a.Connect(ctx)
	if err != nil {
		cancel()
		t.Fatal("live: Connect failed; check that the claude binary is installed and supported")
	}
	t.Cleanup(func() { // let the adapter end its children before the test returns
		cancel()
		timeout := time.After(15 * time.Second)
		for {
			select {
			case _, ok := <-ch:
				if !ok {
					return
				}
			case <-timeout:
				return
			}
		}
	})
	return &liveRig{a: a, ch: ch, sid: sid}
}

func liveCtx(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), liveTimeout)
	t.Cleanup(cancel)
	return ctx
}

// await consumes events until one of the session satisfies pred. what is fixed text.
func (r *liveRig) await(t *testing.T, what string, pred func(provider.Event) bool) provider.Event {
	t.Helper()
	timeout := time.After(liveTimeout)
	for {
		select {
		case ev, ok := <-r.ch:
			if !ok {
				t.Fatal("live: the event channel closed while waiting for " + what)
			}
			if ev.SessionID == r.sid && pred(ev) {
				return ev
			}
		case <-timeout:
			t.Fatal("live: timed out waiting for " + what)
		}
	}
}

func ofType(typ string) func(provider.Event) bool {
	return func(ev provider.Event) bool { return ev.Type == typ }
}

func isIdle(ev provider.Event) bool {
	if ev.Type != provider.SessionStatus {
		return false
	}
	var s struct {
		Status struct {
			Type string `json:"type"`
		} `json:"status"`
	}
	return json.Unmarshal(ev.Raw, &s) == nil && s.Status.Type == "idle"
}

func (r *liveRig) send(t *testing.T, text string) {
	t.Helper()
	if err := r.a.SendPrompt(liveCtx(t), r.sid, text); err != nil {
		t.Fatal("live: SendPrompt failed")
	}
}

// Resume the session, send a harmless prompt, and read the new turn back from the
// on-disk transcript through Messages.
func TestLiveSendPromptAndReadTranscript(t *testing.T) {
	r := newLiveRig(t)
	before, err := r.a.Messages(liveCtx(t), r.sid, 100000)
	if err != nil {
		t.Fatal("live: Messages failed before the prompt; does the session have a transcript on disk?")
	}
	r.send(t, "Reply with the single word ok and do not use any tool.")
	r.await(t, "the turn to start", func(ev provider.Event) bool { return ev.Type == provider.SessionStatus })
	r.await(t, "the turn to finish", isIdle)

	after, err := r.a.Messages(liveCtx(t), r.sid, 100000)
	if err != nil {
		t.Fatal("live: Messages failed after the prompt")
	}
	if len(after) <= len(before) {
		t.Fatal("live: the transcript did not grow after the turn")
	}
	assistant := false
	for _, m := range after[len(before):] {
		if m.Role == "assistant" {
			assistant = true
		}
	}
	if !assistant {
		t.Fatal("live: the new transcript entries hold no assistant message")
	}

	unknown := "00000000-0000-4000-8000-000000000000"
	if _, err := r.a.Messages(liveCtx(t), unknown, 10); !errors.Is(err, provider.ErrSessionNotFound) {
		t.Fatal("live: Messages of an unknown session is not ErrSessionNotFound")
	}
}

// The live commands write a file, because Claude Code asks only for commands that
// change something: a read-only one such as echo runs without an ask, and a
// standalone sleep is blocked before the permission step.
const (
	liveApproveCommand = "touch tsukuru-live-ok.txt"
	liveAbortCommand   = "touch tsukuru-live-abort.txt"
)

// Approve one Bash call: the ask arrives as a permission card, once lets the
// command run, and the turn finishes.
func TestLiveApproveBash(t *testing.T) {
	r := newLiveRig(t)
	r.send(t, "Run exactly this Bash command, then stop: "+liveApproveCommand)
	asked := r.await(t, "the Bash permission to be asked", ofType(provider.PermissionAsked))
	var raw struct {
		Action    *string  `json:"action"`
		Resources []string `json:"resources"`
	}
	if err := json.Unmarshal(asked.Raw, &raw); err != nil || raw.Action == nil || *raw.Action != "Bash" || len(raw.Resources) == 0 {
		t.Fatal("live: the permission request is not a normalized Bash ask")
	}
	if err := r.a.ReplyPermission(liveCtx(t), r.sid, asked.PermissionID, provider.Once); err != nil {
		t.Fatal("live: ReplyPermission failed")
	}
	r.await(t, "the permission to be replied", func(ev provider.Event) bool {
		return ev.Type == provider.PermissionReplied && ev.PermissionID == asked.PermissionID
	})
	r.await(t, "the turn to finish", isIdle)
	if pending, err := r.a.UnresolvedPermissions(liveCtx(t)); err != nil || len(pending) != 0 {
		t.Fatal("live: a permission is still pending after the turn")
	}
}

// Abort a turn held on a permission: the ask is withdrawn, the turn ends with the
// aborted error and idle, and a prompt afterwards still works. The command never
// runs, since the abort lands while its ask is pending.
func TestLiveAbortTurn(t *testing.T) {
	r := newLiveRig(t)
	r.send(t, "Run exactly this Bash command, then stop: "+liveAbortCommand)
	asked := r.await(t, "the Bash permission to be asked", ofType(provider.PermissionAsked))
	if err := r.a.Abort(liveCtx(t), r.sid); err != nil {
		t.Fatal("live: Abort failed")
	}
	r.await(t, "the permission to be replied", func(ev provider.Event) bool {
		return ev.Type == provider.PermissionReplied && ev.PermissionID == asked.PermissionID
	})
	r.await(t, "the aborted error", func(ev provider.Event) bool {
		return ev.Type == provider.SessionError && bytes.Contains(ev.Raw, []byte("MessageAbortedError"))
	})
	r.await(t, "the session to go idle", isIdle)

	// The aborted child is retired; the next prompt resumes the session in a new one.
	r.send(t, "Reply with the single word ok and do not use any tool.")
	r.await(t, "the follow-up turn to finish", isIdle)
}

// liveTests lists every test that needs the real CLI, for the skip proof below.
var liveTests = map[string]func(*testing.T){
	"SendPromptAndReadTranscript": TestLiveSendPromptAndReadTranscript,
	"ApproveBash":                 TestLiveApproveBash,
	"AbortTurn":                   TestLiveAbortTurn,
}

// noRealClaude makes sure a regression in a gate cannot start the real CLI: the
// binary is a missing file and PATH is empty.
func noRealClaude(t *testing.T) {
	t.Helper()
	t.Setenv("TSUKURU_CLAUDE_BIN", t.TempDir()+string(os.PathSeparator)+"missing")
	t.Setenv("PATH", "")
}

// Without TSUKURU_CLAUDE_LIVE=1 every live test skips, even with a valid session id.
func TestLiveSkippedWithoutEnv(t *testing.T) {
	noRealClaude(t)
	t.Setenv(liveSessionEnv, liveSampleSID)
	for _, v := range []string{"", "0", "true", "yes", "11", " 1"} { // only the exact value 1 opts in
		t.Setenv(liveEnv, v)
		for name, fn := range liveTests {
			skipped := false
			t.Run(name, func(t *testing.T) {
				defer func() { skipped = t.Skipped() }()
				fn(t)
			})
			if !skipped {
				t.Errorf("live test %s ran with %s=%q", name, liveEnv, v)
			}
		}
	}
}

// With the opt-in but no usable session id the live tests skip with a fixed message.
func TestLiveSkippedWithoutValidSession(t *testing.T) {
	noRealClaude(t)
	t.Setenv(liveEnv, "1")
	for _, sid := range []string{"", "not-a-uuid", liveSampleSID + "0", " " + liveSampleSID} {
		t.Setenv(liveSessionEnv, sid)
		for name, fn := range liveTests {
			skipped := false
			t.Run(name, func(t *testing.T) {
				defer func() { skipped = t.Skipped() }()
				fn(t)
			})
			if !skipped {
				t.Errorf("live test %s ran with an unusable session id", name)
			}
		}
	}
}

// The gate opens exactly when it should: a gate that always skipped would turn the
// user's run into a silent pass.
func TestLiveGateOpensWithEnvAndSession(t *testing.T) {
	noRealClaude(t)
	t.Setenv(liveEnv, "1")
	t.Setenv(liveSessionEnv, liveSampleSID)
	var got string
	skipped := false
	t.Run("gate", func(t *testing.T) {
		defer func() { skipped = t.Skipped() }()
		got = liveGate(t)
	})
	if want := runtime.GOOS != "windows"; skipped != want {
		t.Fatalf("gate skipped = %v on %s, want %v", skipped, runtime.GOOS, want)
	}
	if !skipped && got != liveSampleSID {
		t.Fatal("the gate did not return the session id")
	}
}
