package opencode

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"tsukuru/node/internal/provider"
	"tsukuru/node/internal/provider/opencode/ocstub"
)

// askedFrame is a v2 permission.asked frame carrying the full live request (action, id,
// resources, save, sessionID, source).
func askedFrame(sid, pid string) string {
	return ocstub.Frame("permission.asked", map[string]any{
		"action": "shell", "id": pid, "resources": []string{"echo hi"}, "save": "never", "sessionID": sid, "source": "tool",
	})
}

func v2Decode(frame string) (string, json.RawMessage, string, bool) {
	return v2{newClient("http://127.0.0.1:1", "")}.decode(frame)
}

func envelope(typ, data string) string {
	return `{"id":"evt_1","created":5,"type":"` + typ + `","data":` + data + `}`
}

// session.execution.started is the one busy signal: it decodes to the status shape the
// tracker parses.
func TestV2DecodeStartedBusy(t *testing.T) {
	typ, props, sid, resync := v2Decode(envelope("session.execution.started", `{"sessionID":"ses_1"}`))
	if typ != provider.SessionStatus || sid != "ses_1" || !resync {
		t.Fatalf("decode = %q %s %q %v", typ, props, sid, resync)
	}
	if !jsonEqual(t, props, `{"sessionID":"ses_1","status":{"type":"busy"}}`) {
		t.Fatalf("props = %s, want a busy status", props)
	}
	ev := newTracker().frame(typ, props)
	if ev == nil || ev.Type != provider.SessionStatus || ev.SessionID != "ses_1" || !strings.Contains(string(ev.Raw), `"busy"`) {
		t.Fatalf("tracker event = %+v", ev)
	}
}

func jsonEqual(t *testing.T, got json.RawMessage, want string) bool {
	t.Helper()
	var a, b any
	if json.Unmarshal(got, &a) != nil || json.Unmarshal([]byte(want), &b) != nil {
		return false
	}
	return reflect.DeepEqual(a, b)
}

// permission.asked data is the full request: props is data verbatim, so the event Raw
// carries action and resources for the human who has to decide.
func TestV2DecodePermissionAsked(t *testing.T) {
	data := `{"action":"shell","id":"per_1","resources":["echo hi"],"save":"never","sessionID":"ses_1","source":"tool"}`
	typ, props, sid, resync := v2Decode(envelope("permission.asked", data))
	if typ != provider.PermissionAsked || string(props) != data || sid != "ses_1" || !resync {
		t.Fatalf("decode = %q %s %q %v", typ, props, sid, resync)
	}
	ev := newTracker().frame(typ, props)
	if ev == nil || ev.PermissionID != "per_1" || ev.SessionID != "ses_1" || string(ev.Raw) != data {
		t.Fatalf("tracker event = %+v", ev)
	}
}

func TestV2DecodePermissionReplied(t *testing.T) {
	data := `{"reply":"once","requestID":"per_1","sessionID":"ses_1"}`
	typ, props, sid, resync := v2Decode(envelope("permission.replied", data))
	if typ != provider.PermissionReplied || string(props) != data || sid != "ses_1" || !resync {
		t.Fatalf("decode = %q %s %q %v", typ, props, sid, resync)
	}
	tr := newTracker()
	tr.pending["per_1"] = "ses_1"
	ev := tr.frame(typ, props)
	if ev == nil || ev.PermissionID != "per_1" || ev.SessionID != "ses_1" {
		t.Fatalf("tracker event = %+v", ev)
	}
}

// Idle and error are never decoded from frames: the terminal names only ask for a resync, and
// a frame that borrows a v1 status or error name is not trusted either.
func TestV2IdleErrorNotDecoded(t *testing.T) {
	for _, name := range []string{
		"session.execution.succeeded", "session.execution.failed", "session.execution.interrupted",
		"session.status", "session.error", "session.idle",
	} {
		data := `{"sessionID":"ses_1","status":{"type":"idle"},"error":{"name":"X"}}`
		typ, props, _, resync := v2Decode(envelope(name, data))
		if ev := newTracker().frame(typ, props); ev != nil {
			t.Errorf("%s decoded to %+v: only a resync may end a run", name, ev)
		}
		if want := strings.HasPrefix(name, "session.execution."); resync != want {
			t.Errorf("%s: resync = %v, want %v", name, resync, want)
		}
	}
}

func TestV2UnknownIgnored(t *testing.T) {
	for _, name := range []string{"session.text.delta", "session.step.ended", "project.updated", "server.connected", "nonsense"} {
		typ, props, _, resync := v2Decode(envelope(name, `{"sessionID":"ses_1","id":"x"}`))
		if ev := newTracker().frame(typ, props); ev != nil || resync {
			t.Errorf("%s: event %+v resync %v, want neither", name, ev, resync)
		}
	}
}

// The live asked frame goes out before the resync it triggers, and the resync that follows
// finds it already tracked: one asked, not a live one plus a synthetic one.
func TestV2AskedEmittedBeforeResync(t *testing.T) {
	stub, ch := connectedV2(t, func(*Adapter) {})
	stub.Ask("s1", "p1")
	stub.Emit(askedFrame("s1", "p1"))
	ev := recv(t, ch)
	if ev.Type != provider.PermissionAsked || ev.PermissionID != "p1" || synthetic(ev) || !strings.Contains(string(ev.Raw), `"resources"`) {
		t.Fatalf("first event %+v (%s), want the live asked with the full request", ev, ev.Raw)
	}
	if ev := recv(t, ch); ev.Type != provider.SessionStatus || !synthetic(ev) {
		t.Fatalf("second event %+v, want the resync's busy (no second asked)", ev)
	}
	settle()
	if got := hits(stub, resyncReq); got != 2 {
		t.Fatalf("resyncs = %d, want attach + 1", got)
	}
}

// A started frame is the busy event itself, ahead of the resync it triggers.
func TestV2StartedEmitsBusyBeforeResync(t *testing.T) {
	stub, ch := connectedV2(t, func(*Adapter) {})
	stub.Ask("s1", "p1")
	stub.Emit(started("s1"))
	if ev := recv(t, ch); ev.Type != provider.SessionStatus || ev.SessionID != "s1" || synthetic(ev) {
		t.Fatalf("first event %+v (%s), want the live busy", ev, ev.Raw)
	}
	if ev := recv(t, ch); ev.Type != provider.PermissionAsked || !synthetic(ev) {
		t.Fatalf("second event %+v, want the resync's asked", ev)
	}
}

// The attach resync's asked event carries the whole request, and it is marked synthetic.
func TestV2PermissionsKeepRaw(t *testing.T) {
	stub := ocstub.NewV2("")
	stub.Ask("s1", "p1")
	a := v2Adapter(t, stub, nil)
	perms, err := a.backend().permissions(bg, []string{"s1"})
	if err != nil || len(perms) != 1 {
		t.Fatalf("permissions = %v, %v", perms, err)
	}
	var got map[string]any
	if json.Unmarshal(perms[0].Raw, &got) != nil || got["action"] != "bash" || got["id"] != "p1" || got["sessionID"] != "s1" || got["resources"] == nil {
		t.Fatalf("Raw = %s, want the full request", perms[0].Raw)
	}

	ch := connectV2(t, stub, func(*Adapter) {})
	ev := recv(t, ch)
	if ev.Type != provider.PermissionAsked || !synthetic(ev) || ev.PermissionID != "p1" {
		t.Fatalf("attach event %+v", ev)
	}
	var raw map[string]any
	if json.Unmarshal(ev.Raw, &raw) != nil || raw["action"] != "bash" || raw["resources"] == nil || raw["synthetic"] != true {
		t.Fatalf("attach asked Raw = %s, want the full request plus synthetic", ev.Raw)
	}
}

// Raw stays in memory: marshaling a perm never writes it out.
func TestPermRawNotSerialized(t *testing.T) {
	b, err := json.Marshal(perm{ID: "p1", SessionID: "s1", Raw: json.RawMessage(`{"secret":"x"}`)})
	if err != nil || strings.Contains(string(b), "secret") || strings.Contains(string(b), "Raw") {
		t.Fatalf("marshal = %s, %v", b, err)
	}
}
