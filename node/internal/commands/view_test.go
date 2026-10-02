package commands

import (
	"encoding/json"
	"strings"
	"testing"

	"tsukuru/node/internal/events"
	"tsukuru/node/internal/provider"
)

// chain builds the command.transitioned rows of one command: one per state, seq and ts
// ascending (t1, t2, ...). mod edits the payload of the row of the state it names.
func chain(t *testing.T, mod map[State]func(*payload), states ...State) []events.Event {
	t.Helper()
	var rows []events.Event
	for i, st := range states {
		p := payload{CommandID: "cmd-1", Kind: kind, State: st, PermissionID: "perm-1", Reply: provider.Once}
		if f := mod[st]; f != nil {
			f(&p)
		}
		b, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		rows = append(rows, events.Event{Seq: int64(10 + i), TS: "t" + string(rune('1'+i)), Type: transitioned,
			SessionID: "s1", CorrelationID: "cmd-1", Payload: b})
	}
	return rows
}

func TestViewOf(t *testing.T) {
	open := []State{Requested, Accepted, Dispatched, Acknowledged}
	for _, c := range []struct {
		name string
		rows []events.Event
		want View
	}{
		{"open: ACKNOWLEDGED has no completed_at and no error", chain(t, nil, open...),
			View{State: Acknowledged, UpdatedAt: "t4"}},
		{"SUCCEEDED: updated_at is completed_at", chain(t, nil, append(open, Executing, Succeeded)...),
			View{State: Succeeded, UpdatedAt: "t6", CompletedAt: "t6"}},
		{"FAILED carries the error", chain(t, map[State]func(*payload){Failed: fail("provider_error", "boom")},
			Requested, Accepted, Dispatched, Failed),
			View{State: Failed, UpdatedAt: "t4", CompletedAt: "t4", Error: &ViewError{Code: "provider_error", Message: "boom"}}},
		{"REJECTED keeps its reason and has no error", chain(t, map[State]func(*payload){
			Rejected: func(p *payload) { p.Reason = "already_resolved" }}, Requested, Rejected),
			View{State: Rejected, Reason: "already_resolved", UpdatedAt: "t2", CompletedAt: "t2"}},
		{"CANCELLED aborted", chain(t, map[State]func(*payload){
			Cancelled: func(p *payload) { p.Reason = "aborted" }}, Requested, Accepted, Dispatched, Acknowledged, Cancelled),
			View{State: Cancelled, Reason: "aborted", UpdatedAt: "t5", CompletedAt: "t5"}},
	} {
		got, err := ViewOf(c.rows)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		c.want.CommandID, c.want.Kind, c.want.SessionID, c.want.PermissionID = "cmd-1", kind, "s1", "perm-1"
		c.want.Reply, c.want.CreatedAt = provider.Once, "t1"
		if got.Error != nil && c.want.Error != nil {
			if *got.Error != *c.want.Error {
				t.Fatalf("%s: error %+v, want %+v", c.name, *got.Error, *c.want.Error)
			}
			got.Error, c.want.Error = nil, nil
		}
		if got != c.want {
			t.Fatalf("%s:\n got %+v\nwant %+v", c.name, got, c.want)
		}
	}
}

// TestViewOfJSON: completed_at and error are absent keys, not empty values, unless set.
func TestViewOfJSON(t *testing.T) {
	for _, c := range []struct {
		name               string
		rows               []events.Event
		completed, errored bool
	}{
		{"open", chain(t, nil, Requested, Accepted, Dispatched), false, false},
		{"succeeded", chain(t, nil, Requested, Accepted, Dispatched, Acknowledged, Executing, Succeeded), true, false},
		{"failed", chain(t, map[State]func(*payload){Failed: fail("provider_error", "boom")},
			Requested, Accepted, Dispatched, Failed), true, true},
	} {
		v, err := ViewOf(c.rows)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(v)
		var m map[string]any
		json.Unmarshal(b, &m)
		if _, ok := m["completed_at"]; ok != c.completed {
			t.Fatalf("%s: completed_at present=%v in %s", c.name, ok, b)
		}
		if _, ok := m["error"]; ok != c.errored {
			t.Fatalf("%s: error present=%v in %s", c.name, ok, b)
		}
		for _, k := range []string{"command_id", "kind", "session_id", "permission_id", "reply", "state", "created_at", "updated_at"} {
			if _, ok := m[k]; !ok {
				t.Fatalf("%s: %s missing in %s", c.name, k, b)
			}
		}
	}
}

func TestViewOfErrors(t *testing.T) {
	if _, err := ViewOf(nil); err == nil {
		t.Fatal("no rows: want an error")
	}
	bad := chain(t, nil, Requested)
	bad[0].Payload = json.RawMessage(`{`)
	if _, err := ViewOf(bad); err == nil || !strings.Contains(err.Error(), "payload") {
		t.Fatalf("bad payload: err = %v", err)
	}
}

// Pre-ledger rows have no causation_id; the view does not read it.
func TestViewOfIgnoresCausation(t *testing.T) {
	rows := chain(t, nil, Requested, Accepted)
	for i := range rows {
		rows[i].CausationID = int64(i)
	}
	a, _ := ViewOf(rows)
	for i := range rows {
		rows[i].CausationID = 0
	}
	if b, err := ViewOf(rows); err != nil || a != b {
		t.Fatalf("causation changes the view: %+v vs %+v (%v)", a, b, err)
	}
}
