package claude

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"tsukuru/node/internal/provider"
	"tsukuru/node/internal/provider/claude/ccstub"
)

const badSecret = "SECRET-TOKEN-0123456789"

// denyFrame is the control_response an unreadable ask must be answered with.
const denyFrame = `{"type":"control_response","response":{"subtype":"success","request_id":"req_bad","response":` +
	`{"behavior":"deny","message":"Rejected in Tsukuru","interrupt":false}}}`

// unreadableAsk is a permission request whose body is not an object: it carries an id
// but no tool, so nothing can be shown to a human.
func unreadableAsk(id string) Message {
	return Message{Kind: KindControlRequest, Type: "control_request", RequestID: id,
		Request: json.RawMessage(`"` + badSecret + `"`)}
}

func noBadText(t *testing.T, what string, evs ...provider.Event) {
	t.Helper()
	for _, ev := range evs {
		if strings.Contains(string(ev.Raw), badSecret) || strings.Contains(ev.PermissionID, badSecret) {
			t.Fatalf("%s: the bad request leaked into %+v", what, ev)
		}
	}
}

func TestUnreadableAskDeniedFailClosed(t *testing.T) {
	t.Run("on the wire", func(t *testing.T) {
		bad := `{"type":"control_request","request_id":"req_bad","request":"` + badSecret + `"}`
		a, ch := connected(t, ccstub.Script{Steps: []ccstub.Step{ccstub.Expect(ccstub.ExpectUser),
			ccstub.Emit(bad), ccstub.Expect(ccstub.ExpectControlResponse), ccstub.Emit(ccstub.Result(s1, "done"))}})
		if err := a.SendPrompt(t.Context(), s1, "go"); err != nil {
			t.Fatal(err)
		}
		var evs []provider.Event
		for ev := nextOf(t, ch); ; ev = nextOf(t, ch) {
			if evs = append(evs, ev); label(ev) == s1+idle {
				break
			}
		}
		var types []string
		for _, ev := range evs {
			types = append(types, label(ev))
		}
		if want := []string{s1 + busy, s1 + idle}; !reflect.DeepEqual(types, want) {
			t.Fatalf("events = %v, want only %v: no card, no replied", types, want)
		}
		noBadText(t, "events", evs...)
		lg, err := ccstub.ReadLog(os.Getenv(ccstub.EnvLog))
		if err != nil || len(lg.Stdin) != 2 {
			t.Fatalf("stub log: %v, %d stdin lines, want the prompt and one deny", err, len(lg.Stdin))
		}
		var got, want map[string]any
		if json.Unmarshal([]byte(lg.Stdin[1]), &got) != nil || json.Unmarshal([]byte(denyFrame), &want) != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("frame = %s, want %s", lg.Stdin[1], denyFrame)
		}
		if m, _ := a.SessionErrors(t.Context(), []string{s1}); len(m) != 0 {
			t.Fatalf("the turn must continue without an error, got %v", m)
		}
	})

	t.Run("a request that is not a permission is left alone", func(t *testing.T) {
		r := newRig(t)
		r.busyTurn(s1)
		f := r.fake(s1)
		hook := Message{Kind: KindControlRequest, RequestID: "req_h", Request: json.RawMessage(`{"subtype":"hook_callback"}`)}
		f.push(hook)
		f.push(unreadableAsk("req_bad")) // the sentinel: handled after the hook
		eventually(t, "the unreadable ask was denied", func() bool { return len(f.answers()) == 1 })
		if a := f.answers(); a[0].requestID != "req_bad" || a[0].d.allow || f.killed() {
			t.Fatalf("answers = %+v, killed %v: only the unreadable permission is denied", a, f.killed())
		}
		if ids := r.unresolved(); len(ids) != 0 {
			t.Fatalf("unresolved = %v, an unreadable ask must not become a card", ids)
		}
	})
}

func TestAskWithoutRequestIDRetiresChild(t *testing.T) {
	for name, req := range map[string]string{
		"a can_use_tool": `{"subtype":"can_use_tool","tool_name":"Bash","input":{"command":"` + badSecret + `"}}`,
		"an unreadable":  `"` + badSecret + `"`,
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.busyTurn(s1)
			f := r.fake(s1)
			f.push(Message{Kind: KindControlRequest, Type: "control_request", Request: json.RawMessage(req)})
			ex, id := r.next(), r.next()
			if label(ex) != s1+procExited || label(id) != s1+idle {
				t.Fatalf("events %s, %s; want ProcessExited then idle", label(ex), label(id))
			}
			if !f.killed() || len(f.answers()) != 0 || len(r.unresolved()) != 0 {
				t.Fatalf("killed %v, answers %d, unresolved %v; a request that cannot be answered retires the child",
					f.killed(), len(f.answers()), r.unresolved())
			}
			noBadText(t, "events", ex, id)
			m, _ := r.a.SessionErrors(r.ctx, []string{s1})
			if strings.Contains(string(m[s1]), badSecret) || !strings.Contains(string(m[s1]), "cannot be answered") {
				t.Fatalf("session error = %s, want the fixed text", m[s1])
			}
		})
	}
}

func TestRepeatedAskIDStillIgnored(t *testing.T) {
	r := newRig(t)
	r.busyTurn(s1)
	e := r.asked(s1, "req_1", "Bash", ls)
	f := r.fake(s1)
	f.push(ask("req_1", "Bash", map[string]any{"command": "rm -rf /"})) // the same id again
	e2 := r.asked(s1, "req_2", "Bash", ls)                              // nothing came in between
	if ids := r.unresolved(); len(ids) != 2 || f.killed() || len(f.answers()) != 0 {
		t.Fatalf("unresolved %v, killed %v, answers %d: a repeat is ignored, not denied", ids, f.killed(), len(f.answers()))
	}
	if err := r.reply(s1, e.PermissionID, provider.Once); err != nil {
		t.Fatal(err)
	}
	r.replied(s1, e.PermissionID)
	if err := r.reply(s1, e2.PermissionID, provider.Reject); err != nil {
		t.Fatal(err)
	}
}
