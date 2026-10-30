package claude

import (
	"os"
	"reflect"
	"strings"
	"testing"

	"tsukuru/node/internal/provider"
	"tsukuru/node/internal/provider/claude/ccstub"
)

const (
	abortedRow = "MessageAbortedError"
	errorRow   = "provider.session.error"
)

// commandIDs are the distinct commands that have any transition row, in first-seen order.
func (r *svcRig) commandIDs() (ids []string) {
	seen := map[string]bool{}
	for _, e := range r.rows() {
		if e.Type == "command.transitioned" && !seen[e.CorrelationID] {
			seen[e.CorrelationID] = true
			ids = append(ids, e.CorrelationID)
		}
	}
	return ids
}

// seqOf is the log position of the first row of typ whose payload holds sub (0 when none).
func (r *svcRig) seqOf(typ, sub string) int64 {
	for _, e := range r.rows() {
		if e.Type == typ && strings.Contains(string(e.Payload), sub) {
			return e.Seq
		}
	}
	return 0
}

// stdinKinds are the frames the stub child read, reduced to "user", "control_response" or
// the control request subtype.
func stdinKinds(t *testing.T) (kinds []string) {
	t.Helper()
	lg, err := ccstub.ReadLog(os.Getenv(ccstub.EnvLog))
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range lg.Stdin {
		switch {
		case strings.Contains(l, `"subtype":"interrupt"`):
			kinds = append(kinds, "interrupt")
		case strings.Contains(l, `"type":"control_response"`):
			kinds = append(kinds, "control_response")
		case strings.Contains(l, `"type":"user"`):
			kinds = append(kinds, "user")
		default:
			kinds = append(kinds, "other")
		}
	}
	return kinds
}

// An approved reply_permission command that is still open when the human aborts is CANCELLED by
// the Service before the provider is called; the abort creates no command, and the
// MessageAbortedError it provokes finds nothing open, so it neither fails that command nor any other.
func TestServiceAbortKeyedCancelsOpenReplyPermissionCommands(t *testing.T) {
	r := newSvcRig(t, nil, askSteps(ccstub.Expect(ccstub.ExpectControlResponse),
		ccstub.Expect(ccstub.ExpectInterrupt), ccstub.Emit(ccstub.Interrupted(s1))))
	r.serve()
	r.prompt("go")
	cmd := r.approve(r.askedIDs(1)[0], provider.Once)
	r.waitTrailEnd(cmd, "EXECUTING") // approved, the run is in flight: the command is open
	if got := r.trail(cmd); !reflect.DeepEqual(got, chainToExecuting) {
		t.Fatalf("trail before the abort = %v, want %v", got, chainToExecuting)
	}

	if _, _, err := r.svc.AbortKeyed(t.Context(), "key-1", s1); err != nil {
		t.Fatalf("AbortKeyed: %v", err)
	}
	// The child answers the interrupt: MessageAbortedError, then idle.
	eventually(t, "the aborted error and idle were ingested", func() bool {
		return r.count(errorRow, abortedRow) == 1 && r.count("provider.session.status", idleRow) == 1
	})

	want := append(append([]string(nil), chainToExecuting...), "CANCELLED")
	if got := r.trail(cmd); !reflect.DeepEqual(got, want) {
		t.Fatalf("trail = %v, want %v (CANCELLED stays terminal; no FAILED, no SUCCEEDED)", got, want)
	}
	tr := r.transitions(cmd)
	if last := tr[len(tr)-1]; last["reason"] != "aborted" || last["error_code"] != nil {
		t.Fatalf("last row = %v, want CANCELLED reason aborted without an error code", last)
	}
	if ids := r.commandIDs(); !reflect.DeepEqual(ids, []string{cmd}) {
		t.Fatalf("commands = %v, want only %s: the abort and the prompt create none", ids, cmd)
	}
	for _, p := range r.transitions("") {
		if p["state"] == "FAILED" || p["state"] == "SUCCEEDED" {
			t.Fatalf("the aborted run moved a command to %v", p["state"])
		}
	}
	if c, ab := r.seqOf("command.transitioned", `"CANCELLED"`), r.seqOf(errorRow, abortedRow); c == 0 || ab == 0 || c > ab {
		t.Fatalf("CANCELLED at %d, MessageAbortedError at %d: the cancel must come first", c, ab)
	}
	if got, want := stdinKinds(t), []string{"user", "control_response", "interrupt"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("frames to the child = %v, want %v (the abort reached the provider)", got, want)
	}
}

// D9: an interrupt Tsukuru did not ask for (the CLI ends the turn by itself with an interrupted
// result) is a failed run: the open reply_permission command FAILS provider_error and no abort
// is involved. Prompts create no command.
func TestServiceExternalInterruptFailsOpenReplyPermissionProviderError(t *testing.T) {
	r := newSvcRig(t, nil, askSteps(ccstub.Expect(ccstub.ExpectControlResponse),
		ccstub.Emit(ccstub.Interrupted(s1))))
	r.serve()
	r.prompt("go")
	pid := r.askedIDs(1)[0]
	if ids := r.commandIDs(); len(ids) != 0 {
		t.Fatalf("commands before the human answered: %v; a prompt creates none", ids)
	}
	cmd := r.approve(pid, provider.Once)
	r.waitTrailEnd(cmd, "FAILED")
	tr := r.transitions(cmd)
	last := tr[len(tr)-1]
	// The error can beat the replied event (then ACKNOWLEDGED goes straight to FAILED).
	if last["error_code"] != "provider_error" || last["error_message"] != runErrorMessage {
		t.Fatalf("last row = %v, want FAILED provider_error with the fixed text", last)
	}
	for _, s := range r.trail(cmd) {
		if s == "SUCCEEDED" || s == "CANCELLED" {
			t.Fatalf("an external interrupt ended the command %s: %v", s, r.trail(cmd))
		}
	}
	if n := r.count(errorRow, abortedRow); n != 0 {
		t.Fatalf("%d MessageAbortedError rows, want 0: Tsukuru did not abort", n)
	}
	if n := r.count("node.abort", ""); n != 0 {
		t.Fatalf("%d node.abort rows, want 0", n)
	}
	if ids := r.commandIDs(); !reflect.DeepEqual(ids, []string{cmd}) {
		t.Fatalf("commands = %v, want only %s", ids, cmd)
	}
	if got, want := stdinKinds(t), []string{"user", "control_response"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("frames to the child = %v, want %v (Tsukuru wrote no interrupt)", got, want)
	}
}
