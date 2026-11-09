package claude

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"tsukuru/node/internal/provider"
)

type created struct {
	id  string
	err error
}

// create runs CreateSession in the background and returns the child it spawned. Like the
// Service's call, its ctx is not the adapter's lifetime.
func (r *rig) create(dir, prompt string) (<-chan created, *fakeSess) {
	r.t.Helper()
	done := make(chan created, 1)
	n := r.spawned()
	go func() {
		id, err := r.a.CreateSession(context.Background(), dir, prompt)
		done <- created{id, err}
	}()
	eventually(r.t, "the child is spawned", func() bool { return r.spawned() > n })
	r.mu.Lock()
	defer r.mu.Unlock()
	return done, r.all[n]
}

func (r *rig) result(done <-chan created) created {
	r.t.Helper()
	select {
	case c := <-done:
		return c
	case <-time.After(guard):
		r.t.Fatal("CreateSession did not return")
		return created{}
	}
}

func initMsg(sid string) Message {
	return Message{Kind: KindSystemInit, Type: "system", Subtype: "init", SessionID: sid}
}

// A new session is spawned in the folder without a session id (no --resume), the prompt is
// written, and the id comes from system/init; the session is then busy until its result.
func TestCreateSessionSpawnsNewInDir(t *testing.T) {
	r := newRig(t)
	done, f := r.create("/work/repo", "build it")
	eventually(t, "the prompt is written", func() bool { return len(f.texts()) == 1 })
	f.push(initMsg(s1))
	c := r.result(done)
	if c.err != nil || c.id != s1 {
		t.Fatalf("CreateSession = %q, %v; want %s", c.id, c.err, s1)
	}
	cfg := r.spawns[0]
	if !cfg.New || cfg.SessionID != "" || cfg.Dir != "/work/repo" || cfg.Bin != "claude-test" {
		t.Fatalf("spawn = %+v, want a new session in /work/repo", cfg)
	}
	if got := f.texts(); !reflect.DeepEqual(got, []string{"build it"}) {
		t.Fatalf("stdin = %q", got)
	}
	r.expect(s1 + busy)
	f.push(result("success", false))
	r.expect(s1 + idle)
	r.prompt(s1, "more") // the live child is reused: no second spawn
	if r.spawned() != 1 {
		t.Fatalf("spawned %d, want the created child reused", r.spawned())
	}
}

// A permission request that arrives before init is kept and delivered once the session id is
// known, after busy: nothing is lost and nothing is announced under an unknown id.
func TestCreateSessionAskBeforeInit(t *testing.T) {
	r := newRig(t)
	done, f := r.create("/work", "x")
	f.push(ask("req-1", "Bash", map[string]any{"command": "ls"}))
	f.push(initMsg(s1))
	if c := r.result(done); c.err != nil || c.id != s1 {
		t.Fatalf("CreateSession = %q, %v", c.id, c.err)
	}
	r.expect(s1+busy, provider.PermissionAsked)
	if got := r.unresolved(); len(got) != 1 {
		t.Fatalf("unresolved = %v, want the early ask", got)
	}
}

// No init within the bound: the child is killed and waited for, the error is fixed text and
// no event is emitted.
func TestCreateSessionInitTimeout(t *testing.T) {
	r := newRig(t)
	done, f := r.create("/work", "x")
	f.push(ask("req-1", "Bash", map[string]any{"command": "ls"})) // it waits for an answer that never comes
	eventually(t, "the init timer is armed", func() bool { return len(r.clk.pending(r.a.initWait)) == 1 })
	r.clk.fire(t, r.a.initWait)
	c := r.result(done)
	if c.id != "" || !errors.Is(c.err, errNoInit) {
		t.Fatalf("CreateSession = %q, %v; want errNoInit", c.id, c.err)
	}
	if !f.killed() || !f.ended() {
		t.Fatalf("killed %v, waited %v: the child must be killed and waited for", f.killed(), f.ended())
	}
	stays(t, r.out, "an event was emitted")
	if n := len(r.unresolved()); n != 0 || len(r.status()) != 0 {
		t.Fatalf("unresolved %d, status %v: nothing may remain", n, r.status())
	}
}

// A child that ends before init, or reports an id that is not a UUID, fails cleanly too.
func TestCreateSessionChildEndsBeforeInit(t *testing.T) {
	r := newRig(t)
	done, f := r.create("/work", "x")
	f.end()
	if c := r.result(done); c.id != "" || !errors.Is(c.err, errEndedBeforeInit) {
		t.Fatalf("CreateSession = %q, %v; want errEndedBeforeInit", c.id, c.err)
	}
	stays(t, r.out, "an event was emitted")
}

func TestCreateSessionBadInitID(t *testing.T) {
	r := newRig(t)
	done, f := r.create("/work", "x")
	f.push(initMsg("--dangerous-flag"))
	if c := r.result(done); c.id != "" || !errors.Is(c.err, errBadInit) {
		t.Fatalf("CreateSession = %q, %v; want errBadInit", c.id, c.err)
	}
	if !f.killed() {
		t.Fatal("the child was not killed")
	}
}

// Every failure is fixed text: never the prompt or the folder.
func TestCreateSessionErrorsAreFixed(t *testing.T) {
	for name, fail := range map[string]func(r *rig, f *fakeSess){
		"timeout": func(r *rig, f *fakeSess) {
			eventually(r.t, "timer", func() bool { return len(r.clk.pending(r.a.initWait)) == 1 })
			r.clk.fire(r.t, r.a.initWait)
		},
		"ended":  func(_ *rig, f *fakeSess) { f.end() },
		"bad id": func(_ *rig, f *fakeSess) { f.push(initMsg("SECRET-PROMPT")) },
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			done, f := r.create(`C:\SECRET-DIR`, "SECRET-PROMPT")
			fail(r, f)
			c := r.result(done)
			if c.err == nil || strings.Contains(c.err.Error(), "SECRET") {
				t.Fatalf("error %v, want fixed text", c.err)
			}
		})
	}
	r := newRig(t)
	r.sendErr = errors.New("SECRET-PROMPT write failed")
	if _, err := r.a.CreateSession(r.ctx, `C:\SECRET-DIR`, "SECRET-PROMPT"); err == nil || strings.Contains(err.Error(), "SECRET") {
		t.Fatalf("write failure: %v, want fixed text", err)
	}
	if !r.all[0].killed() {
		t.Fatal("a child whose prompt could not be written must be killed")
	}
}

// Nothing is spawned while the adapter is not connected or shutting down, and a shutdown
// during the wait ends the child.
func TestCreateSessionWhileClosing(t *testing.T) {
	if _, err := New(Config{}).CreateSession(context.Background(), "/w", "x"); !errors.Is(err, errNotConnected) {
		t.Fatalf("not connected: %v", err)
	}
	r := newRig(t)
	done, f := r.create("/work", "x")
	r.cancel() // the Node stops
	if c := r.result(done); c.id != "" || !errors.Is(c.err, errClosing) {
		t.Fatalf("CreateSession = %q, %v; want errClosing", c.id, c.err)
	}
	if !f.killed() {
		t.Fatal("the child outlived the shutdown")
	}
	if _, err := r.a.CreateSession(r.ctx, "/w", "x"); !errors.Is(err, errClosing) {
		t.Fatalf("after shutdown: %v, want errClosing", err)
	}
}

func TestClaudeCanStartSessions(t *testing.T) {
	if !New(Config{}).Capabilities().StartSession {
		t.Fatal("Claude must report start_session")
	}
}

// The bound on the init wait stays below the Service's 30 s provider budget.
func TestInitWaitBelowProviderBudget(t *testing.T) {
	if w := New(Config{}).initWait; w <= 0 || w >= 30*time.Second {
		t.Fatalf("initWait = %v, want 0 < w < 30s", w)
	}
}
