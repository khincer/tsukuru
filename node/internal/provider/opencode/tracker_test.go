package opencode

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// noStatus is a server that lists no active session.
var noStatus = map[string]struct{ Type string }{}

var boom = json.RawMessage(`{"name":"ProviderError","data":{"message":"boom"}}`)

func TestTrackerResyncRanSeedsNoEvents(t *testing.T) {
	tr := newTracker()
	if evs := tr.resync(nil, noStatus, nil, map[string]string{"s1": "m1"}, nil); len(evs) != 0 {
		t.Fatalf("a first sighting of a finished run emitted %v", render(evs))
	}
	if tr.ends["s1"] != "m1" || len(tr.busy) != 0 {
		t.Fatalf("ends = %v busy = %v, want s1 seeded and nothing busy", tr.ends, tr.busy)
	}
}

func TestTrackerResyncCompletedRunEmitsBusyErrorIdle(t *testing.T) {
	tr := newTracker()
	tr.ends["s1"] = "m1"
	evs := tr.resync(nil, noStatus, map[string]json.RawMessage{"s1": boom}, map[string]string{"s1": "m2"}, nil)
	want := []string{"session.status|s1|", "session.error|s1|", "session.status|s1|"}
	if got := render(evs); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
	for _, ev := range evs {
		if !synthetic(ev) {
			t.Errorf("%s raw %s lacks synthetic", ev.Type, ev.Raw)
		}
	}
	if !strings.Contains(string(evs[0].Raw), `"busy"`) || !strings.Contains(string(evs[1].Raw), `"boom"`) || !strings.Contains(string(evs[2].Raw), `"idle"`) {
		t.Errorf("raws %s | %s | %s", evs[0].Raw, evs[1].Raw, evs[2].Raw)
	}
	if tr.ends["s1"] != "m2" || len(tr.busy) != 0 {
		t.Fatalf("ends = %v busy = %v, want m2 and nothing busy", tr.ends, tr.busy)
	}
}

func TestTrackerResyncCompletedRunWithoutErrorSkipsError(t *testing.T) {
	tr := newTracker()
	tr.ends["s1"] = "m1"
	evs := tr.resync(nil, noStatus, nil, map[string]string{"s1": "m2"}, nil)
	if got, want := render(evs), []string{"session.status|s1|", "session.status|s1|"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestTrackerResyncSameIDNoDuplicate(t *testing.T) {
	tr := newTracker()
	tr.ends["s1"] = "m1"
	if evs := tr.resync(nil, noStatus, map[string]json.RawMessage{"s1": boom}, map[string]string{"s1": "m1"}, nil); len(evs) != 0 {
		t.Fatalf("the same run again emitted %v", render(evs))
	}
	if evs := tr.resync(nil, noStatus, nil, map[string]string{"s1": ""}, nil); len(evs) != 0 || tr.ends["s1"] != "m1" {
		t.Fatalf("an empty id emitted %v or changed ends to %v", render(evs), tr.ends)
	}
}

func TestTrackerResyncGonePrunesEnds(t *testing.T) {
	tr := newTracker()
	tr.ends["s1"], tr.ends["s2"] = "m1", "m1"
	if evs := tr.resync(nil, noStatus, nil, map[string]string{}, []string{"s1"}); len(evs) != 0 {
		t.Fatalf("a gone session emitted %v", render(evs))
	}
	if _, kept := tr.ends["s1"]; kept || tr.ends["s2"] != "m1" {
		t.Fatalf("ends = %v, want only s2", tr.ends)
	}
}

// A session the tracker held busy that ended in this resync gets its idle (and error) from the
// busy diff; the run detector must not emit a second busy/idle for the same run.
func TestTrackerResyncBusyDiffThenEnds(t *testing.T) {
	tr := newTracker()
	run(tr, stat("s1", "busy"))
	tr.ends["s1"] = "m1"
	evs := tr.resync(nil, noStatus, map[string]json.RawMessage{"s1": boom}, map[string]string{"s1": "m2"}, nil)
	if got, want := render(evs), []string{"session.error|s1|", "session.status|s1|"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
	if tr.ends["s1"] != "m2" {
		t.Fatalf("ends = %v, want m2 recorded after the busy diff", tr.ends)
	}
	if evs := tr.resync(nil, noStatus, nil, map[string]string{"s1": "m2"}, nil); len(evs) != 0 {
		t.Fatalf("the next resync emitted %v", render(evs))
	}
}

// A v1 resync passes nil ran and gone: ends is never touched.
func TestTrackerResyncNilRanLeavesEnds(t *testing.T) {
	tr := newTracker()
	tr.ends["s1"] = "m1"
	if evs := tr.resync(nil, noStatus, nil, nil, nil); len(evs) != 0 || tr.ends["s1"] != "m1" {
		t.Fatalf("got %v, ends %v", render(evs), tr.ends)
	}
}
