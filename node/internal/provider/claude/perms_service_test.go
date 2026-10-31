package claude

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"tsukuru/node/internal/commands"
	"tsukuru/node/internal/events"
	"tsukuru/node/internal/provider"
	"tsukuru/node/internal/provider/claude/ccstub"
)

// svcRig is one "Node process": a real Adapter over a ccstub child, driven through the
// real commands.Service over a store. A second rig over the same store is a restart.
type svcRig struct {
	t      *testing.T
	a      *Adapter
	svc    *commands.Service
	st     *events.Store
	ch     <-chan provider.Event
	cancel context.CancelFunc
	done   chan struct{}
	once   sync.Once
}

func newSvcRig(t *testing.T, st *events.Store, sc ccstub.Script) *svcRig {
	t.Helper()
	if st == nil {
		var err error
		if st, err = events.Open(":memory:"); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { st.Close() })
	}
	a, ch := connected(t, sc)
	r := &svcRig{t: t, a: a, st: st, ch: ch, svc: commands.New(st, a, time.Now), cancel: func() {}}
	t.Cleanup(r.crash)
	return r
}

// serve starts feeding the provider's events to the Service.
func (r *svcRig) serve() {
	ctx, cancel := context.WithCancel(context.Background())
	r.cancel, r.done = cancel, make(chan struct{})
	go func(done chan struct{}) { defer close(done); _ = r.svc.Run(ctx, r.ch) }(r.done)
}

// crash ends the Node abruptly: the Service stops ingesting first, then the children die
// (their last events are lost, like in a real crash).
func (r *svcRig) crash() {
	r.once.Do(func() {
		r.cancel()
		if r.done != nil {
			<-r.done
		}
		r.a.mu.Lock()
		defer r.a.mu.Unlock()
		for _, p := range r.a.procs {
			p.s.kill()
		}
	})
}

func (r *svcRig) rows() []events.Event {
	r.t.Helper()
	evs, err := r.st.Read(r.t.Context(), 0)
	if err != nil {
		r.t.Fatal(err)
	}
	return evs
}

// transitions are the command.transitioned payloads of cmdID ("" means every command).
func (r *svcRig) transitions(cmdID string) (out []map[string]any) {
	for _, e := range r.rows() {
		var p map[string]any
		if e.Type == "command.transitioned" && (cmdID == "" || e.CorrelationID == cmdID) && json.Unmarshal(e.Payload, &p) == nil {
			out = append(out, p)
		}
	}
	return out
}

func (r *svcRig) trail(cmdID string) (out []string) {
	for _, p := range r.transitions(cmdID) {
		out = append(out, p["state"].(string))
	}
	return out
}

func (r *svcRig) waitTrailEnd(cmdID, state string) {
	r.t.Helper()
	eventually(r.t, "command "+cmdID+" reached "+state, func() bool {
		tr := r.trail(cmdID)
		return len(tr) > 0 && tr[len(tr)-1] == state
	})
}

// count is the number of log rows of typ whose payload contains sub.
func (r *svcRig) count(typ, sub string) (n int) {
	for _, e := range r.rows() {
		if e.Type == typ && strings.Contains(string(e.Payload), sub) {
			n++
		}
	}
	return n
}

// askedIDs waits for n asked rows and returns their permission ids, oldest first.
func (r *svcRig) askedIDs(n int) (ids []string) {
	r.t.Helper()
	eventually(r.t, "asked rows", func() bool { return r.count("provider.permission.asked", "") >= n })
	for _, e := range r.rows() {
		var p struct {
			PermissionID string `json:"permission_id"`
		}
		if e.Type == "provider.permission.asked" && json.Unmarshal(e.Payload, &p) == nil {
			ids = append(ids, p.PermissionID)
		}
	}
	return ids
}

func (r *svcRig) approve(pid string, rep provider.Reply) string {
	r.t.Helper()
	id, err := r.svc.Approve(r.t.Context(), pid, rep)
	if err != nil {
		r.t.Fatalf("Approve: %v", err)
	}
	return id
}

func (r *svcRig) prompt(text string) {
	r.t.Helper()
	if err := r.svc.Prompt(r.t.Context(), s1, text); err != nil {
		r.t.Fatalf("Prompt: %v", err)
	}
}

const idleRow = `"type":"idle"`

func askSteps(after ...ccstub.Step) ccstub.Script {
	steps := []ccstub.Step{ccstub.Expect(ccstub.ExpectUser),
		ccstub.Emit(ccstub.Ask("req_1", "Bash", "toolu_1", map[string]any{"command": "ls"}))}
	return ccstub.Script{Steps: append(steps, after...)}
}

var (
	chainToExecuting = []string{"REQUESTED", "ACCEPTED", "DISPATCHED", "ACKNOWLEDGED", "EXECUTING"}
	wantSuccess      = append(append([]string(nil), chainToExecuting...), "SUCCEEDED")
)

func TestServiceApproveThenIdleSucceeds(t *testing.T) {
	r := newSvcRig(t, nil, askSteps(ccstub.Expect(ccstub.ExpectControlResponse), ccstub.Emit(ccstub.Result(s1, "done"))))
	r.serve()
	r.prompt("go")
	pid := r.askedIDs(1)[0]
	cmd := r.approve(pid, provider.Once)
	r.waitTrailEnd(cmd, "SUCCEEDED")
	if got := r.trail(cmd); !reflect.DeepEqual(got, wantSuccess) {
		t.Fatalf("trail = %v, want %v (ACK, EXECUTING on replied, SUCCEEDED on idle)", got, wantSuccess)
	}
	if n := r.count("provider.permission.replied", pid); n != 1 {
		t.Fatalf("%d replied rows for %s, want 1", n, pid)
	}
}

func TestServiceResultErrorFailsCommandProviderError(t *testing.T) {
	r := newSvcRig(t, nil, askSteps(ccstub.Expect(ccstub.ExpectControlResponse),
		ccstub.Emit(ccstub.ResultErr(s1, "error_during_execution", "aborted_tools"))))
	r.serve()
	r.prompt("go")
	cmd := r.approve(r.askedIDs(1)[0], provider.Once)
	r.waitTrailEnd(cmd, "FAILED")
	tr := r.transitions(cmd)
	last := tr[len(tr)-1]
	// The error can beat the replied event (then ACKNOWLEDGED goes straight to FAILED).
	if last["error_code"] != "provider_error" || last["error_message"] != runErrorMessage {
		t.Fatalf("last row = %v, want FAILED provider_error with the fixed text", last)
	}
	for _, s := range r.trail(cmd) {
		if s == "SUCCEEDED" {
			t.Fatalf("a failed run succeeded the command: %v", r.trail(cmd))
		}
	}
}

func TestServiceRestartNonDurableNoFalseSuccessNoGhost(t *testing.T) {
	r1 := newSvcRig(t, nil, ccstub.Script{Steps: []ccstub.Step{ccstub.Expect(ccstub.ExpectUser),
		ccstub.Emit(ccstub.Ask("req_1", "Bash", "toolu_1", map[string]any{"command": "ls"}),
			ccstub.Ask("req_2", "Bash", "toolu_2", map[string]any{"command": "pwd"})),
		ccstub.Expect(ccstub.ExpectControlResponse), ccstub.Hang()}})
	r1.serve()
	r1.prompt("go")
	ids := r1.askedIDs(2)
	cmd := r1.approve(ids[0], provider.Once)
	r1.waitTrailEnd(cmd, "EXECUTING") // the run is in flight: the Node dies here
	r1.crash()

	r2 := newSvcRig(t, r1.st, ccstub.Script{Steps: []ccstub.Step{ccstub.Expect(ccstub.ExpectUser),
		ccstub.Emit(ccstub.Result(s1, "done"))}})
	if err := r2.svc.RunRecovery(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := r2.svc.ReconcileApprovals(t.Context()); err != nil {
		t.Fatal(err)
	}
	tr := r2.transitions(cmd)
	if last := tr[len(tr)-1]; last["state"] != "FAILED" || last["error_code"] != "recovery_interrupted" {
		t.Fatalf("after the restart the command is %v, want FAILED recovery_interrupted", last)
	}
	if _, pending, err := r2.st.Pending(t.Context()); err != nil || len(pending) != 0 {
		t.Fatalf("pending after reconcile = %v, %v; the unanswered card must expire", pending, err)
	}
	if n := r2.count("provider.permission.replied", ids[1]); n != 1 {
		t.Fatalf("%d replied rows for the ghost %s, want 1 (synthetic)", n, ids[1])
	}
	ghost := r2.approve(ids[1], provider.Once) // nothing can answer it now
	if got := r2.trail(ghost); !reflect.DeepEqual(got, []string{"REQUESTED", "REJECTED"}) {
		t.Fatalf("approving the ghost: trail %v, want REQUESTED, REJECTED", got)
	}

	r2.serve()
	r2.prompt("again")
	eventually(t, "the new run ended", func() bool { return r2.count("provider.session.status", idleRow) >= 1 })
	for _, p := range r2.transitions("") {
		if p["state"] == "SUCCEEDED" {
			t.Fatalf("a later run's idle succeeded a command of the dead Node: %v", p)
		}
	}
}

// A result that beats the answer ends the run (idle), but the command for the ask is created only
// when the human answers, so no earlier idle can succeed it.
func TestServiceResultWhileAskPendingDoesNotSucceedReplyCommand(t *testing.T) {
	// The run's result beats the answer and the child reports nothing after it: the
	// reopened turn ends at the late-wait bound, so the command FAILS (never a
	// SUCCEEDED from an unrelated later turn) and the session does not stay busy.
	r := newSvcRig(t, nil, askSteps(ccstub.Emit(ccstub.Result(s1, "early")),
		ccstub.Expect(ccstub.ExpectControlResponse), ccstub.Hang()))
	clk := &clock{}
	r.a.afterFunc, r.a.lateWait = clk.afterFunc, lateTestWait // nothing fires on its own
	r.serve()
	r.prompt("go")
	pid := r.askedIDs(1)[0]
	eventually(t, "the early idle was ingested", func() bool { return r.count("provider.session.status", idleRow) == 1 })
	if m, _ := r.a.SessionStatusMap(t.Context()); m[s1] != "busy" {
		t.Fatalf("status = %v, want busy while the ask is pending", m)
	}
	if tr := r.transitions(""); len(tr) != 0 {
		t.Fatalf("commands before the human answered: %v", tr)
	}
	cmd := r.approve(pid, provider.Once)
	eventually(t, "the replied event was ingested", func() bool { return len(r.trail(cmd)) >= len(chainToExecuting) })
	if got := r.trail(cmd); !reflect.DeepEqual(got, chainToExecuting) {
		t.Fatalf("trail = %v, want %v and no SUCCEEDED", got, chainToExecuting)
	}
	if m, _ := r.a.SessionStatusMap(t.Context()); m[s1] != "busy" {
		t.Fatalf("status = %v, want busy while the reopened turn waits", m)
	}
	clk.fire(t, lateTestWait)
	r.waitTrailEnd(cmd, "FAILED")
	tr := r.transitions(cmd)
	if last := tr[len(tr)-1]; last["error_code"] != "provider_error" || last["error_message"] != lateMessage {
		t.Fatalf("last row = %v, want FAILED provider_error with the fixed late-wait text", last)
	}
	if got := r.trail(cmd); !reflect.DeepEqual(got, append(append([]string(nil), chainToExecuting...), "FAILED")) {
		t.Fatalf("trail = %v", got)
	}
	if m, _ := r.a.SessionStatusMap(t.Context()); len(m) != 0 {
		t.Fatalf("status = %v after the bound, want idle", m)
	}
}

func TestServiceLateReplyReopensTurnAndItsResultSucceeds(t *testing.T) {
	// The run's result beats the answer; the answer reopens the turn, and the child's
	// next result ends it the normal way.
	r := newSvcRig(t, nil, askSteps(ccstub.Emit(ccstub.Result(s1, "early")),
		ccstub.Expect(ccstub.ExpectControlResponse), ccstub.Emit(ccstub.Result(s1, "late"))))
	r.serve()
	r.prompt("go")
	pid := r.askedIDs(1)[0]
	eventually(t, "the early idle was ingested", func() bool { return r.count("provider.session.status", idleRow) == 1 })
	cmd := r.approve(pid, provider.Once)
	r.waitTrailEnd(cmd, "SUCCEEDED")
	if got := r.trail(cmd); !reflect.DeepEqual(got, wantSuccess) {
		t.Fatalf("trail = %v, want %v", got, wantSuccess)
	}
	if n := r.count("provider.session.status", idleRow); n != 2 {
		t.Fatalf("%d idle rows, want 2 (the early result and the reopened turn's result)", n)
	}
}

func TestServiceScrubsToolInputInPersistedAsked(t *testing.T) {
	const (
		token  = "sk-ant-TOKENLIKE0123456789abcdef"
		paired = "pairingcodevalue0123"
	)
	input := map[string]any{"command": "curl -H 'x-api-key: " + token + "' --token=hunter2value " + paired}
	r := newSvcRig(t, nil, ccstub.Script{Steps: []ccstub.Step{ccstub.Expect(ccstub.ExpectUser),
		ccstub.Emit(ccstub.Ask("req_1", "Bash", "toolu_1", input)), ccstub.Hang()}})
	r.svc.AddSecret(paired)
	r.serve()
	r.prompt("go")
	r.askedIDs(1)
	var stored string
	for _, e := range r.rows() {
		stored += string(e.Payload) + "\n"
	}
	for _, bad := range []string{token, "TOKENLIKE0123", "hunter2value", paired} {
		if strings.Contains(stored, bad) {
			t.Fatalf("the persisted log still holds %q:\n%s", bad, stored)
		}
	}
	for _, want := range []string{"[scrubbed]", `"Bash"`, "curl"} {
		if !strings.Contains(stored, want) {
			t.Fatalf("the persisted asked payload lost %q:\n%s", want, stored)
		}
	}
}
