package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tsukuru/node/internal/provider"
	"tsukuru/node/internal/provider/opencode/ocstub"
)

func TestNewRejectsUnsafeURL(t *testing.T) {
	tests := []struct {
		name, url string
		ok        bool
	}{
		{"loopback http", "http://127.0.0.1:4096", true},
		{"localhost http", "http://localhost:4096", true},
		{"ipv6 loopback http", "http://[::1]:4096", true},
		{"remote https", "https://example.com", true},
		{"userinfo", "http://user:s3cret@127.0.0.1:4096", false},
		{"userinfo user only", "https://user@example.com", false},
		{"remote http", "http://example.com", false},
		{"remote http lookalike", "http://127.0.0.1.example.com", false},
		{"other scheme", "ftp://127.0.0.1", false},
		{"no scheme", "127.0.0.1:4096", false},
		{"unparsable", "http://[::1", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			a, err := New(NewConfig(tc.url, "s3cret"))
			if tc.ok != (err == nil) {
				t.Fatalf("ok=%v, err=%v", tc.ok, err)
			}
			if tc.ok && a == nil {
				t.Fatal("nil adapter")
			}
			if err != nil && strings.Contains(err.Error(), "s3cret") {
				t.Fatalf("error leaks password: %v", err)
			}
		})
	}
}

func TestConfigRedacted(t *testing.T) {
	c := NewConfig("http://127.0.0.1:4096", "s3cret")
	var sb strings.Builder
	slog.New(slog.NewTextHandler(&sb, nil)).Info("cfg", "config", c)
	slog.New(slog.NewJSONHandler(&sb, nil)).Info("cfg", "config", &c)
	for name, out := range map[string]string{
		"%v": fmt.Sprintf("%v", c), "%+v": fmt.Sprintf("%+v", c), "%#v": fmt.Sprintf("%#v", c),
		"%s": fmt.Sprintf("%s", c), "%v ptr": fmt.Sprintf("%v", &c), "%#v ptr": fmt.Sprintf("%#v", &c),
		"slog": sb.String(),
	} {
		if strings.Contains(out, "s3cret") {
			t.Errorf("%s leaks the password: %s", name, out)
		}
		if !strings.Contains(out, "127.0.0.1:4096") {
			t.Errorf("%s dropped the URL: %s", name, out)
		}
	}
}

// Rendering a Config that never went through New must not echo URL userinfo
// (scheme and host only), whatever the URL looks like.
func TestConfigRedactsUserinfo(t *testing.T) {
	for _, raw := range []string{
		"http://admin:s3cret@127.0.0.1:4096/path?k=v",
		"https://s3cret@example.com",
		"s3cret:x@127.0.0.1:4096",
		"http://[::1",
		"http://admin:s3cret@[::1",
		"http://s3cret@exa mple.com",
	} {
		c := NewConfig(raw, "pw")
		var sb strings.Builder
		slog.New(slog.NewTextHandler(&sb, nil)).Info("cfg", "config", c)
		slog.New(slog.NewJSONHandler(&sb, nil)).Info("cfg", "config", &c)
		for name, out := range map[string]string{
			"%v": fmt.Sprintf("%v", c), "%+v": fmt.Sprintf("%+v", c), "%#v": fmt.Sprintf("%#v", c), "slog": sb.String(),
		} {
			if strings.Contains(out, "s3cret") || strings.Contains(out, "admin") {
				t.Errorf("%s of %q leaks userinfo: %s", name, raw, out)
			}
		}
	}
	if got := fmt.Sprintf("%v", NewConfig("http://u:p@localhost:1/x", "")); !strings.Contains(got, "http://localhost:1") {
		t.Errorf("host dropped: %s", got)
	}
}

func TestVersionOK(t *testing.T) {
	for v, want := range map[string]bool{
		"1.18.33": true, "1.18.34": true, "1.19.0": true, "1.99.0": true, "1.100.0": true,
		"2.0.0": false, "2.0.29": false, "3.0.0": false, "1.18.32": false, "1.9.99": false, "0.99.99": false,
		"dev": false, "": false, "1.18": false, "1.18.x": false, "1.18.33.1": false, "v1.18.33": false,
	} {
		if got := versionOK(v); got != want {
			t.Errorf("versionOK(%q)=%v, want %v", v, got, want)
		}
	}
}

// fr builds a plain frame; the payload wrapper is tested separately.
func fr(typ, props string) string {
	return fmt.Sprintf(`{"id":"evt_1","type":%q,"properties":%s}`, typ, props)
}

func asked(pid, sid string) string {
	return fr("permission.asked", fmt.Sprintf(`{"id":%q,"sessionID":%q,"permission":"bash"}`, pid, sid))
}
func replied(pid, sid string) string {
	return fr("permission.replied", fmt.Sprintf(`{"sessionID":%q,"requestID":%q,"reply":"once"}`, sid, pid))
}
func stat(sid, typ string) string {
	return fr("session.status", fmt.Sprintf(`{"sessionID":%q,"status":{"type":%q}}`, sid, typ))
}

// run feeds frames to a fresh tracker and renders the emitted events as type|sid|pid.
func run(tr *tracker, frames ...string) (out []string) {
	for _, f := range frames {
		if ev := tr.data(f); ev != nil {
			out = append(out, ev.Type+"|"+ev.SessionID+"|"+ev.PermissionID)
		}
	}
	return
}

func render(evs []provider.Event) (out []string) {
	for _, ev := range evs {
		out = append(out, ev.Type+"|"+ev.SessionID+"|"+ev.PermissionID)
	}
	return
}

func TestTrackerFrame(t *testing.T) {
	wrapped := `{"directory":"/w","payload":{"id":"evt_1","type":"permission.asked","properties":{"id":"per_1","sessionID":"s1"}}}`
	tests := []struct {
		name   string
		frames []string
		want   []string
	}{
		{"plain asked", []string{asked("per_1", "s1")}, []string{"permission.asked|s1|per_1"}},
		{"wrapped asked", []string{wrapped}, []string{"permission.asked|s1|per_1"}},
		{"noise dropped", []string{
			`{"payload":{"type":"sync","syncEvent":{"type":"session.created.1"}}}`,
			fr("server.heartbeat", `{}`), fr("server.connected", `{}`),
			fr("message.part.updated", `{"sessionID":"s1"}`), fr("unknown.thing", `{"sessionID":"s1"}`), `not json`,
		}, nil},
		{"replied maps requestID", []string{asked("per_1", "s1"), replied("per_1", "s1")},
			[]string{"permission.asked|s1|per_1", "permission.replied|s1|per_1"}},
		{"replied falls back to the asked session", []string{asked("per_1", "s1"), fr("permission.replied", `{"requestID":"per_1"}`)},
			[]string{"permission.asked|s1|per_1", "permission.replied|s1|per_1"}},
		{"unknown replied emits nothing", []string{replied("per_9", "s1")}, nil},
		{"double replied emits once", []string{asked("per_1", "s1"), replied("per_1", "s1"), replied("per_1", "s1")},
			[]string{"permission.asked|s1|per_1", "permission.replied|s1|per_1"}},
		{"duplicate asked emits once", []string{asked("per_1", "s1"), asked("per_1", "s1")}, []string{"permission.asked|s1|per_1"}},
		{"double idle", []string{stat("s1", "busy"), stat("s1", "idle"), fr("session.idle", `{"sessionID":"s1"}`)},
			[]string{"session.status|s1|", "session.status|s1|"}},
		{"repeated busy emits once", []string{stat("s1", "busy"), stat("s1", "busy")}, []string{"session.status|s1|"}},
		{"repeated idle emits again", []string{stat("s1", "busy"), stat("s1", "idle"), stat("s1", "idle")},
			[]string{"session.status|s1|", "session.status|s1|", "session.status|s1|"}},
		{"busy idle busy all change", []string{stat("s1", "busy"), stat("s1", "idle"), stat("s1", "busy")},
			[]string{"session.status|s1|", "session.status|s1|", "session.status|s1|"}},
		{"retry ignored", []string{stat("s1", "busy"), stat("s1", "retry"), stat("s1", "busy")}, []string{"session.status|s1|"}},
		{"sessions tracked independently", []string{stat("s1", "busy"), stat("s2", "busy")},
			[]string{"session.status|s1|", "session.status|s2|"}},
		{"empty sessionID dropped", []string{
			fr("session.status", `{"status":{"type":"busy"}}`),
			fr("permission.asked", `{"id":"per_1"}`),
			fr("session.error", `{"error":{"name":"X"}}`),
		}, nil},
		{"error always emitted", []string{
			fr("session.error", `{"sessionID":"s1","error":{"name":"APIError","data":{"message":"402"}}}`),
			fr("session.error", `{"sessionID":"s1","error":{"name":"APIError","data":{"message":"402"}}}`),
		}, []string{"session.error|s1|", "session.error|s1|"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := run(newTracker(), tc.frames...); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got  %q\nwant %q", got, tc.want)
			}
		})
	}
}

func TestTrackerRawIsProperties(t *testing.T) {
	ev := newTracker().data(fr("session.status", `{"sessionID":"s1","status":{"type":"busy"}}`))
	if ev == nil || string(ev.Raw) != `{"sessionID":"s1","status":{"type":"busy"}}` {
		t.Fatalf("raw %v", ev)
	}
}

func TestTrackerResync(t *testing.T) {
	st := func(m map[string]string) map[string]struct{ Type string } {
		out := map[string]struct{ Type string }{}
		for k, v := range m {
			out[k] = struct{ Type string }{v}
		}
		return out
	}
	t.Run("fresh tracker synthesizes permissions first, sorted", func(t *testing.T) {
		tr := newTracker()
		got := tr.resync([]perm{{ID: "per_2", SessionID: "s1"}, {ID: "per_1", SessionID: "s1"}}, st(map[string]string{"s2": "busy", "s1": "retry"}), nil, nil, nil)
		want := []string{"permission.asked|s1|per_1", "permission.asked|s1|per_2", "session.status|s1|", "session.status|s2|"}
		if !reflect.DeepEqual(render(got), want) {
			t.Fatalf("got %q want %q", render(got), want)
		}
		for _, ev := range got {
			if !strings.Contains(string(ev.Raw), `"synthetic":true`) {
				t.Errorf("%s raw %s lacks synthetic", ev.Type, ev.Raw)
			}
		}
	})
	t.Run("vanished permission and absent status", func(t *testing.T) {
		tr := newTracker()
		run(tr, asked("per_1", "s1"), stat("s1", "busy"))
		got := render(tr.resync(nil, st(nil), nil, nil, nil))
		want := []string{"permission.replied|s1|per_1", "session.status|s1|"}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("got %q want %q", got, want)
		}
		if ev := tr.resync(nil, st(nil), nil, nil, nil); len(ev) != 0 {
			t.Fatalf("second resync must dedupe, got %v", render(ev))
		}
	})
	t.Run("idle is synthesized with status idle", func(t *testing.T) {
		tr := newTracker()
		run(tr, stat("s1", "busy"))
		evs := tr.resync(nil, st(map[string]string{"s1": "idle"}), nil, nil, nil)
		if len(evs) != 1 || !strings.Contains(string(evs[0].Raw), `"idle"`) {
			t.Fatalf("got %v", evs)
		}
	})
	t.Run("unchanged state emits nothing", func(t *testing.T) {
		tr := newTracker()
		run(tr, asked("per_1", "s1"), stat("s1", "busy"))
		if evs := tr.resync([]perm{{ID: "per_1", SessionID: "s1"}}, st(map[string]string{"s1": "busy"}), nil, nil, nil); len(evs) != 0 {
			t.Fatalf("got %v", render(evs))
		}
	})
	t.Run("failed busy to idle emits session.error then idle", func(t *testing.T) {
		tr := newTracker()
		run(tr, stat("s1", "busy"))
		e := json.RawMessage(`{"name":"MessageAbortedError","data":{"message":"Aborted"}}`)
		got := tr.resync(nil, st(nil), map[string]json.RawMessage{"s1": e}, nil, nil)
		if r := render(got); !reflect.DeepEqual(r, []string{"session.error|s1|", "session.status|s1|"}) {
			t.Fatalf("got %q", r)
		}
		for _, ev := range got {
			if !synthetic(ev) {
				t.Errorf("%s raw %s lacks synthetic", ev.Type, ev.Raw)
			}
		}
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(got[0].Raw, &raw); err != nil || len(raw) != 3 ||
			string(raw["sessionID"]) != `"s1"` || string(raw["error"]) != string(e) || string(raw["synthetic"]) != "true" {
			t.Fatalf("raw %s: %v", got[0].Raw, err)
		}
	})
	t.Run("failed entry for a still-busy session emits nothing", func(t *testing.T) {
		tr := newTracker()
		run(tr, stat("s1", "busy"))
		if evs := tr.resync(nil, st(map[string]string{"s1": "busy"}), map[string]json.RawMessage{"s1": json.RawMessage(`{}`)}, nil, nil); len(evs) != 0 {
			t.Fatalf("got %v", render(evs))
		}
	})
	t.Run("frames after a resync are deduped against it", func(t *testing.T) {
		tr := newTracker()
		tr.resync([]perm{{ID: "per_1", SessionID: "s1"}}, st(map[string]string{"s1": "busy"}), nil, nil, nil)
		if got := run(tr, asked("per_1", "s1"), stat("s1", "busy")); len(got) != 0 {
			t.Fatalf("got %q", got)
		}
	})
}

// TestTrackerBusyPruned: the busy map holds only live busy sessions, so it cannot grow
// with the number of session ids seen. Idle (live or resync's synthetic one) deletes.
func TestTrackerBusyPruned(t *testing.T) {
	type statuses = map[string]struct{ Type string }
	idle, absent := statuses{"s1": {"idle"}}, statuses{}
	t.Run("live idle clears the entry", func(t *testing.T) {
		tr := newTracker()
		run(tr, stat("s1", "busy"))
		if len(tr.busy) != 1 || !tr.busy["s1"] {
			t.Fatalf("busy = %v, want {s1: true}", tr.busy)
		}
		run(tr, stat("s1", "idle"))
		if len(tr.busy) != 0 {
			t.Fatalf("busy = %v after idle, want empty", tr.busy)
		}
	})
	for name, status := range map[string]statuses{"absent": absent, "idle": idle} {
		t.Run("resync synthetic idle clears the entry, server "+name, func(t *testing.T) {
			tr := newTracker()
			run(tr, stat("s1", "busy"))
			evs := tr.resync(nil, status, nil, nil, nil)
			if len(evs) != 1 || evs[0].Type != provider.SessionStatus || !strings.Contains(string(evs[0].Raw), `"idle"`) {
				t.Fatalf("got %v, want one synthetic idle", render(evs))
			}
			if len(tr.busy) != 0 {
				t.Fatalf("busy = %v after resync idle, want empty", tr.busy)
			}
			if again := tr.resync(nil, status, nil, nil, nil); len(again) != 0 {
				t.Fatalf("second resync emitted %v", render(again))
			}
			if got := run(tr, stat("s1", "busy")); len(got) != 1 {
				t.Fatalf("busy after resync idle: got %q, want one event", got)
			}
		})
	}
	t.Run("resync leaves an unseen idle session out of the map", func(t *testing.T) {
		tr := newTracker()
		if evs := tr.resync(nil, idle, nil, nil, nil); len(evs) != 0 || len(tr.busy) != 0 {
			t.Fatalf("got %v, busy %v, want nothing", render(evs), tr.busy)
		}
	})
	t.Run("resync busy then idle", func(t *testing.T) {
		tr := newTracker()
		if evs := tr.resync(nil, statuses{"s1": {"busy"}}, nil, nil, nil); len(evs) != 1 || !tr.busy["s1"] || len(tr.busy) != 1 {
			t.Fatalf("got %v, busy %v, want one busy and {s1: true}", render(evs), tr.busy)
		}
		if evs := tr.resync(nil, idle, nil, nil, nil); len(evs) != 1 || len(tr.busy) != 0 {
			t.Fatalf("got %v, busy %v, want one idle and empty", render(evs), tr.busy)
		}
	})
	t.Run("many sessions leave the map empty", func(t *testing.T) {
		tr := newTracker()
		for i := range 200 {
			sid := fmt.Sprintf("s%d", i)
			run(tr, stat(sid, "busy"), stat(sid, "idle"))
		}
		if len(tr.busy) != 0 {
			t.Fatalf("len(busy) = %d after 200 busy->idle sessions, want 0", len(tr.busy))
		}
	})
}

// connected starts a stub and a connected adapter; both shut down with the test.
func connected(t *testing.T, pw string) (*ocstub.Stub, *Adapter, <-chan provider.Event) {
	t.Helper()
	return connectedWith(t, pw, func(*Config) {})
}

// connectedWith is connected with a hook to tune the Config (backoff, idle timeout).
func connectedWith(t *testing.T, pw string, tune func(*Config)) (*ocstub.Stub, *Adapter, <-chan provider.Event) {
	t.Helper()
	stub := ocstub.New(pw)
	t.Cleanup(stub.Close)
	cfg := NewConfig(stub.URL(), pw)
	tune(&cfg)
	a, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(bg)
	t.Cleanup(cancel)
	ch, err := a.Connect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return stub, a, ch
}

func recv(t *testing.T, ch <-chan provider.Event) provider.Event {
	t.Helper()
	select {
	case ev, ok := <-ch:
		if !ok {
			t.Fatal("channel closed")
		}
		return ev
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for an event")
		return provider.Event{}
	}
}

func TestConnectFailsClosed(t *testing.T) {
	bothTexts := []string{">= 1.18.33, < 2.0.0", ">= 2.0.29, < 3.0.0"}
	tests := []struct {
		name, serverPW, clientPW, version string
		healthy                           bool
		contains                          []string
		kind                              error // the provider kind the refusal matches; nil for none
	}{
		{"wrong password", "right", "s3cret-wrong", "1.18.33", true, []string{"401", "TSUKURU_OPENCODE_PASSWORD"}, provider.ErrCredentialRejected},
		{"missing password", "right", "", "1.18.33", true, []string{"401", "TSUKURU_OPENCODE_PASSWORD"}, provider.ErrCredentialRejected},
		{"old version", "", "", "1.18.32", true, []string{">= " + MinVersion}, provider.ErrUnsupportedVersion},
		{"unparsable version", "", "", "dev", true, []string{">= " + MinVersion}, provider.ErrUnsupportedVersion},
		{"2.0.0", "", "s3cret", "2.0.0", true, bothTexts, provider.ErrUnsupportedVersion},
		// 1.x-shaped health JSON with a 2.x version is confirmed only by /api/info, which this stub lacks.
		{"2.0.29 health json without info", "", "s3cret", "2.0.29", true, bothTexts, provider.ErrUnsupportedVersion},
		{"3.0.0", "", "s3cret", "3.0.0", true, bothTexts, provider.ErrUnsupportedVersion},
		{"unhealthy", "", "", "1.18.33", false, []string{"unhealthy"}, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			stub := ocstub.New(tc.serverPW)
			defer stub.Close()
			stub.SetVersion(tc.version)
			stub.SetHealthy(tc.healthy)
			a, err := New(NewConfig(stub.URL(), tc.clientPW))
			if err != nil {
				t.Fatal(err)
			}
			ch, err := a.Connect(bg)
			if err == nil || ch != nil {
				t.Fatalf("want error and nil channel, got ch=%v err=%v", ch, err)
			}
			for _, want := range tc.contains {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q lacks %q", err, want)
				}
			}
			if tc.clientPW != "" && strings.Contains(err.Error(), tc.clientPW) {
				t.Errorf("error leaks the password: %v", err)
			}
			for _, k := range []error{provider.ErrCredentialRejected, provider.ErrUnsupportedVersion} {
				if errors.Is(err, k) != (k == tc.kind) {
					t.Errorf("errors.Is(%v, %v) = %v, want %v", err, k, !(k == tc.kind), k == tc.kind)
				}
			}
		})
	}
}

// A reply that is not OpenCode 1.x health JSON is refused with one clear message that
// names only the media type; a body that decodes is accepted whatever its Content-Type.
func TestHealthNotV1(t *testing.T) {
	const pw = "s3cret"
	serve := func(ct, body string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if ct == "" {
				w.Header()["Content-Type"] = nil // otherwise net/http sniffs one
			} else {
				w.Header().Set("Content-Type", ct)
			}
			io.WriteString(w, body)
		}))
	}
	for _, tc := range []struct{ name, ct, body, media string }{
		{"html", "text/html; charset=utf-8", "<!doctype html><html>web ui</html>", "text/html"},
		{"json not health", "application/json", `{"foo":1}`, "application/json"},
		{"plain not json", "text/plain", "not json", "text/plain"},
	} {
		t.Run("refuse "+tc.name, func(t *testing.T) {
			srv := serve(tc.ct, tc.body)
			defer srv.Close()
			a, err := New(NewConfig(srv.URL, pw))
			if err != nil {
				t.Fatal(err)
			}
			ch, err := a.Connect(bg)
			if err == nil || ch != nil {
				t.Fatalf("want error and nil channel, got ch=%v err=%v", ch, err)
			}
			msg := err.Error()
			for _, want := range []string{">= 1.18.33, < 2.0.0", ">= 2.0.29, < 3.0.0"} {
				if !strings.Contains(msg, want) {
					t.Errorf("error %q lacks %q", msg, want)
				}
			}
			for _, bad := range []string{pw, "opencode:" + pw, "doctype", "invalid character", tc.body, "charset"} {
				if strings.Contains(msg, bad) {
					t.Errorf("error %q leaks %q", msg, bad)
				}
			}
		})
	}
	for _, tc := range []struct{ name, ct string }{{"text/plain", "text/plain"}, {"missing header", ""}} {
		t.Run("accept "+tc.name, func(t *testing.T) {
			srv := serve(tc.ct, `{"healthy":true,"version":"1.18.33"}`)
			defer srv.Close()
			h, err := newClient(srv.URL, pw).Health(bg)
			if err != nil || !h.Healthy || h.Version != "1.18.33" {
				t.Fatalf("Health = %+v, %v; want healthy 1.18.33", h, err)
			}
		})
	}
	t.Run("refuse no content type", func(t *testing.T) {
		srv := serve("", "")
		defer srv.Close()
		_, err := newClient(srv.URL, pw).Health(bg)
		if err == nil || !strings.Contains(err.Error(), "(got no content type)") {
			t.Fatalf("err = %v, want one naming no content type", err)
		}
	})
}

func TestConnectAcceptsLastOneX(t *testing.T) {
	stub := ocstub.New("")
	defer stub.Close()
	stub.SetVersion("1.99.0")
	a, err := New(NewConfig(stub.URL(), ""))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(bg)
	defer cancel()
	if ch, err := a.Connect(ctx); err != nil || ch == nil {
		t.Fatalf("1.99.0 must connect, got ch=%v err=%v", ch, err)
	}
}

func TestConnectReady(t *testing.T) {
	stub, a, ch := connected(t, "s3cret")
	stub.Ask("s1", "p1") // issued after Connect returned: must be delivered
	want := []string{"session.status|s1|", "permission.asked|s1|p1"}
	var got []string
	for range want {
		ev := recv(t, ch)
		got = append(got, ev.Type+"|"+ev.SessionID+"|"+ev.PermissionID)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q want %q", got, want)
	}
	if _, err := a.Connect(bg); err == nil {
		t.Fatal("second Connect must fail")
	}
}

func TestShutdownNoLeak(t *testing.T) {
	base := runtime.NumGoroutine()
	stub := ocstub.New("")
	a, err := New(NewConfig(stub.URL(), ""))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(bg)
	ch, err := a.Connect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	stub.Ask("s1", "p1")
	recv(t, ch)
	cancel()
	deadline := time.After(5 * time.Second)
	for open := true; open; { // the channel closes (buffered events may come first)
		select {
		case _, open = <-ch:
		case <-deadline:
			t.Fatal("channel not closed after ctx cancel")
		}
	}
	stub.Close()
	leak := time.After(5 * time.Second) // one deadline for the whole wait, not one per poll
	for n := runtime.NumGoroutine(); n > base; n = runtime.NumGoroutine() {
		select {
		case <-leak:
			t.Fatalf("goroutines %d > baseline %d", n, base)
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func TestReplyLostRaceThroughStub(t *testing.T) {
	stub, a, ch := connected(t, "s3cret")
	stub.Ask("s1", "p1")
	recv(t, ch)
	recv(t, ch)
	if err := a.ReplyPermission(bg, "s1", "p1", provider.Once); err != nil {
		t.Fatal(err)
	}
	if stub.Replies() != 1 {
		t.Fatalf("replies %d", stub.Replies())
	}
	if ev := recv(t, ch); ev.Type != provider.PermissionReplied || ev.PermissionID != "p1" {
		t.Fatalf("got %+v", ev)
	}
	if err := a.ReplyPermission(bg, "s1", "p1", provider.Once); !errors.Is(err, provider.ErrAlreadyResolved) {
		t.Fatalf("second reply: %v", err)
	}
	stub.FailReplies(500)
	if err := a.ReplyPermission(bg, "s1", "p2", provider.Once); err == nil || errors.Is(err, provider.ErrAlreadyResolved) || !strings.Contains(err.Error(), "500") {
		t.Fatalf("failing reply: %v", err)
	}
}

func TestCreateSession(t *testing.T) {
	stub, a, _ := connected(t, "")
	id, err := a.CreateSessionWithRules(bg, []Rule{{Permission: "bash", Pattern: "*", Action: "ask"}})
	if err != nil || id == "" {
		t.Fatalf("id %q err %v", id, err)
	}
	want := `{"permission":[{"permission":"bash","pattern":"*","action":"ask"}]}`
	if got := stub.Sessions(); len(got) != 1 || strings.ReplaceAll(got[0], "\n", "") != want {
		t.Fatalf("stub saw %q, want %q", got, want)
	}
}

// Adapter.Sessions is the client call behind Provider.Sessions, with the adapter's password.
func TestAdapterSessions(t *testing.T) {
	stub, a, _ := connected(t, "s3cret")
	if got, err := a.Sessions(bg); err != nil || len(got) != 0 {
		t.Fatalf("empty stub: %v, %v", got, err)
	}
	stub.AddSession("ses_a")
	stub.AddSession("ses_b")
	got, err := a.Sessions(bg)
	want := []provider.Session{
		{ID: "ses_a", ProjectID: "prj_stub", Directory: "/stub", Title: "Session ses_a", Updated: 2},
		{ID: "ses_b", ProjectID: "prj_stub", Directory: "/stub", Title: "Session ses_b", Updated: 2},
	}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("got %+v, %v; want %+v", got, err, want)
	}
}

// The truth queries ride the existing GET /permission and GET /session/status, so
// what the adapter reports is exactly what the server currently holds.
func TestAdapterTruthQueries(t *testing.T) {
	stub, a, _ := connected(t, "s3cret")
	stub.Ask("s1", "p1")
	stub.Ask("s2", "p2")
	if got, err := a.UnresolvedPermissions(bg); err != nil || !slices.Equal(got, []string{"p1", "p2"}) {
		t.Fatalf("got %q, %v; want [p1 p2]", got, err)
	}
	if got, err := a.SessionStatusMap(bg); err != nil || !reflect.DeepEqual(got, map[string]string{"s1": "busy", "s2": "busy"}) {
		t.Fatalf("status: got %q, %v; want both busy", got, err)
	}

	// resolved elsewhere and one session finished: the answers follow, an unknown
	// session stays absent (absence, not "idle", is what the caller must see)
	stub.ResolveExternally("p1")
	stub.Idle("s1")
	if got, err := a.UnresolvedPermissions(bg); err != nil || !slices.Equal(got, []string{"p2"}) {
		t.Fatalf("after resolve: got %q, %v; want [p2]", got, err)
	}
	got, err := a.SessionStatusMap(bg)
	if err != nil || !reflect.DeepEqual(got, map[string]string{"s2": "busy"}) {
		t.Fatalf("after idle: got %q, %v; want only s2 busy", got, err)
	}
	// GET /session/status lists the non-idle sessions only, so s1 going idle means
	// being dropped. That absence is the idle signal; reporting it idle here would
	// be the same answer wearing the wrong clothes, and would hide a dropped session.
	for _, absent := range []string{"s1", "sZ"} {
		if _, ok := got[absent]; ok {
			t.Errorf("session %q is absent by contract, got status %q", absent, got[absent])
		}
	}
}

// A failing truth query is an error, never a guessed answer: recovery skips the
// command rather than acting on "not listed" or "not busy".
func TestAdapterTruthQueryFailures(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"server error", 500, `{"_tag":"Boom"}`},
		{"not found", 404, `{"_tag":"NotFoundError"}`},
		{"not json", 200, `SECRETBODY`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var paths []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				paths = append(paths, r.Method+" "+r.URL.Path)
				mu.Unlock()
				w.WriteHeader(tc.status)
				w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			a, err := New(NewConfig(srv.URL, ""))
			if err != nil {
				t.Fatal(err)
			}
			if got, err := a.UnresolvedPermissions(bg); err == nil || got != nil {
				t.Fatalf("UnresolvedPermissions: got %q, %v; want nil, error", got, err)
			}
			if got, err := a.SessionStatusMap(bg); err == nil || got != nil {
				t.Fatalf("SessionStatusMap: got %q, %v; want nil, error", got, err)
			}
			mu.Lock()
			defer mu.Unlock()
			want := []string{"GET /permission", "GET /session/status"} // existing endpoints only
			if !reflect.DeepEqual(paths, want) {
				t.Fatalf("requests %q, want %q", paths, want)
			}
		})
	}
}

// fast reconnects almost at once.
func fast(c *Config) { c.Backoff = func(int) time.Duration { return time.Millisecond } }

// waitFor polls cond; the 5s guard only bounds a hang.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !cond(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

func synthetic(ev provider.Event) bool { return strings.Contains(string(ev.Raw), `"synthetic":true`) }

func TestConnectResyncsExisting(t *testing.T) {
	stub := ocstub.New("")
	t.Cleanup(stub.Close)
	stub.Ask("s1", "p1") // already pending before the adapter exists
	a, err := New(NewConfig(stub.URL(), ""))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(bg)
	t.Cleanup(cancel)
	ch, err := a.Connect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	asked, status := recv(t, ch), recv(t, ch)
	if asked.Type != provider.PermissionAsked || asked.PermissionID != "p1" || !synthetic(asked) ||
		status.Type != provider.SessionStatus || status.SessionID != "s1" || !synthetic(status) {
		t.Fatalf("got %+v then %+v", asked, status)
	}
}

func TestReconnectMissedReply(t *testing.T) {
	stub, _, ch := connectedWith(t, "s3cret", fast)
	stub.Ask("s1", "p1")
	recv(t, ch)
	recv(t, ch)
	stub.DropStream(func() { stub.ResolveExternally("p1") })
	ev := recv(t, ch)
	if ev.Type != provider.PermissionReplied || ev.SessionID != "s1" || ev.PermissionID != "p1" || !synthetic(ev) {
		t.Fatalf("got %+v", ev)
	}
	stub.Ask("s1", "p2") // the next event is p2's ask: the reply was synthesized exactly once
	if ev := recv(t, ch); ev.Type != provider.PermissionAsked || ev.PermissionID != "p2" {
		t.Fatalf("got %+v", ev)
	}
}

func TestReconnectMissedIdle(t *testing.T) {
	stub, _, ch := connectedWith(t, "s3cret", fast)
	stub.Ask("s1", "p1")
	recv(t, ch)
	recv(t, ch)
	stub.DropStream(func() { stub.Idle("s1") })
	ev := recv(t, ch)
	if ev.Type != provider.SessionStatus || ev.SessionID != "s1" || !synthetic(ev) || !strings.Contains(string(ev.Raw), `"idle"`) {
		t.Fatalf("got %+v", ev)
	}
	stub.Ask("s1", "p2") // busy again, then p2: neither p1 nor the idle is repeated
	if ev := recv(t, ch); ev.Type != provider.SessionStatus || !strings.Contains(string(ev.Raw), `"busy"`) {
		t.Fatalf("got %+v", ev)
	}
	if ev := recv(t, ch); ev.Type != provider.PermissionAsked || ev.PermissionID != "p2" {
		t.Fatalf("got %+v", ev)
	}
}

func TestDefaultBackoff(t *testing.T) {
	for n := 0; n < 40; n++ {
		lo := 10 * time.Second
		if n < 6 {
			lo = 250 * time.Millisecond << n
		}
		hi := min(lo+lo/4, 10*time.Second)
		if d := defaultBackoff(n); d < lo || d > hi {
			t.Errorf("defaultBackoff(%d)=%v, want within [%v, %v]", n, d, lo, hi)
		}
	}
	seen := map[time.Duration]bool{}
	for i := 0; i < 200; i++ {
		seen[defaultBackoff(2)] = true
	}
	if len(seen) < 2 {
		t.Error("no jitter: 200 samples of one attempt are all equal")
	}
}

func TestBackoffResetsAfterConnected(t *testing.T) {
	var mu sync.Mutex
	var attempts []int
	calls := func() []int { mu.Lock(); defer mu.Unlock(); return slices.Clone(attempts) }
	stub, _, _ := connectedWith(t, "", func(c *Config) {
		c.Backoff = func(n int) time.Duration {
			mu.Lock()
			attempts = append(attempts, n)
			mu.Unlock()
			return time.Millisecond
		}
	})
	// the server refuses /event for the first attempts: the counter climbs
	stub.DropStream(func() { waitFor(t, "two failed attempts", func() bool { return len(calls()) >= 2 }) })
	waitFor(t, "reconnect", func() bool { return stub.Subscriptions() >= 2 })
	if got := calls(); got[0] != 0 || got[1] != 1 {
		t.Fatalf("attempts %v, want 0 then 1", got)
	}
	k := len(calls())
	stub.DropStream(nil)
	waitFor(t, "backoff after the second drop", func() bool { return len(calls()) > k })
	if got := calls()[k]; got != 0 {
		t.Fatalf("first attempt after a successful connect was %d, want 0 (reset)", got)
	}
}

func TestWatchdogReconnects(t *testing.T) {
	stub, _, ch := connectedWith(t, "", func(c *Config) { fast(c); c.IdleTimeout = 50 * time.Millisecond })
	waitFor(t, "a second subscription", func() bool { return stub.Subscriptions() >= 2 }) // the stub sends no frames: silence
	stub.Ask("s1", "p1")                                                                  // and the new stream works
	for ev := recv(t, ch); ev.Type != provider.PermissionAsked || ev.PermissionID != "p1"; ev = recv(t, ch) {
	}
}

// Any frame resets the watchdog: frames every 50ms for 500ms never hit the 300ms timeout.
func TestWatchdogResetsPerFrame(t *testing.T) {
	stub, _, _ := connectedWith(t, "", func(c *Config) { fast(c); c.IdleTimeout = 300 * time.Millisecond })
	for i := 0; i < 10; i++ {
		stub.Idle("s1")
		time.Sleep(50 * time.Millisecond)
	}
	if n := stub.Subscriptions(); n != 1 {
		t.Fatalf("subscriptions %d, want 1: the watchdog fired despite traffic", n)
	}
}

func TestAbortRejectsPending(t *testing.T) {
	stub, a, _ := connected(t, "s3cret")
	stub.Ask("sA", "p1")
	stub.Ask("sA", "p2")
	stub.Ask("sB", "p3")
	if err := a.Abort(bg, "sA"); err != nil {
		t.Fatal(err)
	}
	if got := stub.Pending(); !reflect.DeepEqual(got, []string{"p3"}) || stub.Replies() != 2 {
		t.Fatalf("pending %v replies %d, want [p3] and 2", got, stub.Replies())
	}
	if err := a.Abort(bg, "sZ"); err != nil || !reflect.DeepEqual(stub.Pending(), []string{"p3"}) {
		t.Fatalf("a session with nothing pending: err %v pending %v", err, stub.Pending())
	}
}

func TestAbortReplyErrors(t *testing.T) {
	for _, tc := range []struct {
		name    string
		status  int
		body    string
		wantErr bool
	}{
		{"already resolved is tolerated", 404, `{"_tag":"PermissionNotFoundError"}`, false},
		{"any other failure is reported", 500, `{"_tag":"Boom"}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var replies []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "POST /session/s1/abort":
					w.Write([]byte("true"))
				case "GET /permission":
					w.Write([]byte(`[{"id":"p1","sessionID":"s1"},{"id":"p2","sessionID":"s2"}]`))
				default:
					mu.Lock()
					replies = append(replies, r.Method+" "+r.URL.Path)
					mu.Unlock()
					w.WriteHeader(tc.status)
					w.Write([]byte(tc.body))
				}
			}))
			defer srv.Close()
			a, err := New(NewConfig(srv.URL, ""))
			if err != nil {
				t.Fatal(err)
			}
			if err := a.Abort(bg, "s1"); (err != nil) != tc.wantErr {
				t.Fatalf("err %v, wantErr %v", err, tc.wantErr)
			}
			mu.Lock()
			defer mu.Unlock()
			if want := []string{"POST /permission/p1/reply"}; !reflect.DeepEqual(replies, want) {
				t.Fatalf("replies %v, want %v (only the aborted session's permissions)", replies, want)
			}
		})
	}
}

// connectedSeeded is connectedWith after seed ran on the stub, before the adapter attaches.
func connectedSeeded(t *testing.T, seed func(*ocstub.Stub), tune func(*Config)) (*ocstub.Stub, <-chan provider.Event) {
	t.Helper()
	stub := ocstub.New("")
	t.Cleanup(stub.Close)
	seed(stub)
	cfg := NewConfig(stub.URL(), "")
	tune(&cfg)
	a, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(bg)
	t.Cleanup(cancel)
	ch, err := a.Connect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return stub, ch
}

// projectOf drains events until the permission.asked of pid and returns its project.
func projectOf(t *testing.T, ch <-chan provider.Event, pid string) string {
	t.Helper()
	for {
		if ev := recv(t, ch); ev.Type == provider.PermissionAsked && ev.PermissionID == pid {
			return ev.ProjectID
		}
	}
}

func TestStampsProjectsOnAttach(t *testing.T) {
	stub, ch := connectedSeeded(t, func(s *ocstub.Stub) { s.AddSessionIn("s1", "A"); s.AddSessionIn("s2", "B") }, func(*Config) {})
	stub.Ask("s1", "p1")
	stub.Ask("s2", "p2")
	if got := projectOf(t, ch, "p1"); got != "A" {
		t.Fatalf("s1 project = %q, want A", got)
	}
	if got := projectOf(t, ch, "p2"); got != "B" {
		t.Fatalf("s2 project = %q, want B", got)
	}
}

func TestResyncRefillsProjects(t *testing.T) {
	stub, ch := connectedSeeded(t, func(s *ocstub.Stub) { s.AddSessionIn("s1", "A") }, fast)
	stub.DropStream(func() { stub.AddSessionIn("s3", "C") })
	waitFor(t, "resubscribe", func() bool { return stub.Subscriptions() >= 2 })
	stub.Ask("s3", "p3")
	if got := projectOf(t, ch, "p3"); got != "C" {
		t.Fatalf("s3 project = %q, want C", got)
	}
}

func TestSessionsListFailureKeepsAttach(t *testing.T) {
	stub, ch := connectedSeeded(t, func(s *ocstub.Stub) { s.AddSessionIn("s1", "A") }, fast)
	stub.FailSessions(500)
	stub.DropStream(nil)
	waitFor(t, "resubscribe", func() bool { return stub.Subscriptions() >= 2 })
	stub.Ask("s1", "p1")
	if got := projectOf(t, ch, "p1"); got != "A" { // attach survived and the old map was kept
		t.Fatalf("s1 project = %q, want A", got)
	}
}

// nextOf drains events until one of typ for sid and returns it.
func nextOf(t *testing.T, ch <-chan provider.Event, typ, sid string) provider.Event {
	t.Helper()
	for {
		if ev := recv(t, ch); ev.Type == typ && ev.SessionID == sid {
			return ev
		}
	}
}

func TestLateSessionRefetched(t *testing.T) {
	stub, ch := connectedSeeded(t, func(s *ocstub.Stub) { s.AddSessionIn("s1", "A") }, func(*Config) {})
	base := stub.Listings()
	stub.AddSessionIn("s9", "B") // created after attach
	stub.Idle("s9")
	if got := nextOf(t, ch, provider.SessionStatus, "s9").ProjectID; got != "B" {
		t.Fatalf("s9 project = %q, want B", got)
	}
	if got := stub.Listings() - base; got != 1 {
		t.Fatalf("refetches = %d, want 1", got)
	}
	stub.Idle("s9")
	if got := nextOf(t, ch, provider.SessionStatus, "s9").ProjectID; got != "B" || stub.Listings()-base != 1 {
		t.Fatalf("second s9 event: project %q, refetches %d; want B served from the cache", got, stub.Listings()-base)
	}
}

func TestUnknownSessionOneRefetch(t *testing.T) {
	stub, ch := connectedSeeded(t, func(s *ocstub.Stub) { s.AddSessionIn("s1", "A") }, func(*Config) {})
	base := stub.Listings()
	for range 3 {
		stub.Idle("s_x") // never listed
	}
	for i := range 3 {
		if got := nextOf(t, ch, provider.SessionStatus, "s_x").ProjectID; got != "" {
			t.Fatalf("event %d project = %q, want empty", i, got)
		}
	}
	if got := stub.Listings() - base; got != 1 {
		t.Fatalf("refetches = %d, want 1 (negative cached)", got)
	}
}

func TestRefetchFailureDelivers(t *testing.T) {
	stub, ch := connectedSeeded(t, func(s *ocstub.Stub) { s.AddSessionIn("s1", "A") }, func(*Config) {})
	stub.FailSessions(500)
	stub.AddSessionIn("s9", "B")
	stub.Idle("s9")
	if got := nextOf(t, ch, provider.SessionStatus, "s9").ProjectID; got != "" {
		t.Fatalf("s9 project = %q, want empty on a failed refetch", got)
	}
	stub.Ask("s1", "p1") // the stream continues
	if got := projectOf(t, ch, "p1"); got != "A" {
		t.Fatalf("s1 project = %q, want A", got)
	}
}

func TestResyncSyntheticStamped(t *testing.T) {
	stub, ch := connectedSeeded(t, func(s *ocstub.Stub) { s.AddSessionIn("s1", "A"); s.AddSessionIn("s2", "B") }, fast)
	stub.Ask("s2", "p2") // s2 busy and pending
	projectOf(t, ch, "p2")
	stub.DropStream(func() {
		stub.ResolveExternally("p2")
		stub.Idle("s2")
		stub.Ask("s1", "p1")
	})
	waitFor(t, "resubscribe", func() bool { return stub.Subscriptions() >= 2 })
	if got := projectOf(t, ch, "p1"); got != "A" {
		t.Fatalf("synthetic asked project = %q, want A", got)
	}
	if got := nextOf(t, ch, provider.SessionStatus, "s2").ProjectID; got != "B" {
		t.Fatalf("synthetic idle project = %q, want B", got)
	}
}

// A new epoch clears a cached negative once the list shows the session (replace-vs-merge is not observable: the stub cannot remove sessions).
func TestResyncReplacesNegatives(t *testing.T) {
	stub, ch := connectedSeeded(t, func(s *ocstub.Stub) { s.AddSessionIn("s1", "A") }, fast)
	stub.Idle("s9") // unlisted: negative cached
	if got := nextOf(t, ch, provider.SessionStatus, "s9").ProjectID; got != "" {
		t.Fatalf("s9 project = %q, want empty", got)
	}
	stub.DropStream(func() { stub.AddSessionIn("s9", "B") })
	waitFor(t, "resubscribe", func() bool { return stub.Subscriptions() >= 2 })
	stub.Idle("s9")
	if got := nextOf(t, ch, provider.SessionStatus, "s9").ProjectID; got != "B" {
		t.Fatalf("s9 project after resync = %q, want B (negative cleared)", got)
	}
}

func TestLastError(t *testing.T) {
	user := message{}
	user.Info.Role = "user"
	asst := func(e string) message {
		m := message{}
		m.Info.Role = "assistant"
		m.Info.Error = json.RawMessage(e)
		return m
	}
	boom := `{"name":"SomeUnknownError","data":{"message":"x"}}`
	for _, tc := range []struct {
		name string
		msgs []message
		want string
	}{
		{"empty", nil, ""},
		{"user only", []message{user}, ""},
		{"clean assistant", []message{user, asst("")}, ""},
		{"errored assistant", []message{user, asst(boom)}, boom},
		{"error then user", []message{asst(boom), user}, ""},
		{"null error", []message{user, asst("null")}, ""},
		{"errored then retried", []message{user, asst(boom), user, asst("")}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := lastError(tc.msgs); string(got) != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestAdapterSessionErrors(t *testing.T) {
	stub := ocstub.New("")
	defer stub.Close()
	stub.Ask("s1", "p1")
	stub.Fail("s1")
	stub.Ask("s2", "p2")
	a, err := New(NewConfig(stub.URL(), ""))
	if err != nil {
		t.Fatal(err)
	}
	got, err := a.SessionErrors(bg, []string{"s1", "s2", "gone"})         // gone: 404, skipped
	want := `{"data":{"message":"Aborted"},"name":"MessageAbortedError"}` // the stub's encoding, passed through byte-identical
	if err != nil || len(got) != 1 || string(got["s1"]) != want {
		t.Fatalf("got %s, %v", got, err)
	}
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits++; w.WriteHeader(500) }))
	defer srv.Close()
	b, _ := New(NewConfig(srv.URL, ""))
	if got, err := b.SessionErrors(bg, nil); err != nil || len(got) != 0 || hits != 0 {
		t.Fatalf("empty ids: %v %v hits %d", got, err, hits)
	}
	if got, err := b.SessionErrors(bg, []string{"s1"}); err == nil || got != nil {
		t.Fatalf("500: %v %v", got, err)
	}
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("nope")) }))
	defer bad.Close()
	c, _ := New(NewConfig(bad.URL, ""))
	if got, err := c.SessionErrors(bg, []string{"s1"}); err == nil || got != nil {
		t.Fatalf("bad json: %v %v", got, err)
	}
}

// quiet asserts nothing arrives within a short window.
func quiet(t *testing.T, ch <-chan provider.Event) {
	t.Helper()
	select {
	case ev := <-ch:
		t.Fatalf("unexpected event %+v", ev)
	case <-time.After(300 * time.Millisecond):
	}
}

func askedBusy(t *testing.T) (*ocstub.Stub, <-chan provider.Event) {
	t.Helper()
	stub, _, ch := connectedWith(t, "", fast)
	stub.Ask("s1", "p1")
	recv(t, ch)
	recv(t, ch)
	return stub, ch
}

func wantIdle(t *testing.T, ch <-chan provider.Event) {
	t.Helper()
	if ev := recv(t, ch); ev.Type != provider.SessionStatus || !synthetic(ev) || !strings.Contains(string(ev.Raw), `"idle"`) {
		t.Fatalf("want synthetic idle, got %+v", ev)
	}
}

func wantSessionError(t *testing.T, ch <-chan provider.Event) {
	t.Helper()
	ev := recv(t, ch)
	if ev.Type != provider.SessionError || ev.SessionID != "s1" || !synthetic(ev) ||
		!strings.Contains(string(ev.Raw), `"name":"MessageAbortedError"`) {
		t.Fatalf("want synthetic session.error, got %+v (%s)", ev, ev.Raw)
	}
}

func TestReconnectMissedFailure(t *testing.T) {
	t.Run("failed session emits error then idle", func(t *testing.T) {
		stub, ch := askedBusy(t)
		stub.DropStream(func() { stub.Fail("s1") })
		wantSessionError(t, ch)
		wantIdle(t, ch)
	})
	t.Run("errored then retried emits only idle", func(t *testing.T) {
		stub, ch := askedBusy(t)
		stub.DropStream(func() {
			stub.Fail("s1")
			stub.Ask("s1", "p2")
			stub.ResolveExternally("p2")
			stub.Idle("s1")
		})
		wantIdle(t, ch)
	})
	t.Run("message read failure retries until restored", func(t *testing.T) {
		stub, ch := askedBusy(t)
		stub.DropStream(func() { stub.Fail("s1"); stub.FailMessages(500) })
		quiet(t, ch)
		stub.FailMessages(0)
		wantSessionError(t, ch)
		wantIdle(t, ch)
	})
	t.Run("no busy to idle transition reads no messages", func(t *testing.T) {
		stub, ch := askedBusy(t)
		stub.FailMessages(500)
		stub.DropStream(func() { stub.ResolveExternally("p1") })
		if ev := recv(t, ch); ev.Type != provider.PermissionReplied {
			t.Fatalf("got %+v", ev)
		}
	})
	t.Run("missing session counts as no error", func(t *testing.T) {
		stub, ch := askedBusy(t)
		stub.DropStream(func() { stub.Fail("s1"); stub.FailMessages(404) })
		wantIdle(t, ch)
	})
}

// Until the 1.x mapping lands the adapter reports transcripts as unsupported, which the
// API surfaces as a provider failure; it must not pose as "no such session".
func TestAdapterMessagesUnsupported(t *testing.T) {
	a, err := New(Config{URL: "http://127.0.0.1:1"})
	if err != nil {
		t.Fatal(err)
	}
	got, err := a.Messages(context.Background(), "s1", 5)
	if !errors.Is(err, errors.ErrUnsupported) || errors.Is(err, provider.ErrSessionNotFound) || got != nil {
		t.Errorf("Messages = %v, %v; want nil and ErrUnsupported only", got, err)
	}
}

// New stores the configured idle timeout as given; Connect fills the backend's default
// only when it is unset, and keeps an explicit value.
func TestConnectSetsIdleFromBackend(t *testing.T) {
	for _, tc := range []struct {
		name         string
		set, wantNew time.Duration
		want         time.Duration
	}{
		{"unset", 0, 0, idleDefault},
		{"negative", -time.Second, -time.Second, idleDefault},
		{"explicit", 5 * time.Minute, 5 * time.Minute, 5 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stub := ocstub.New("")
			t.Cleanup(stub.Close)
			cfg := NewConfig(stub.URL(), "")
			cfg.IdleTimeout = tc.set
			a, err := New(cfg)
			if err != nil {
				t.Fatal(err)
			}
			if a.idle != tc.wantNew {
				t.Fatalf("idle after New = %v, want %v (stored as given)", a.idle, tc.wantNew)
			}
			ctx, cancel := context.WithCancel(bg)
			t.Cleanup(cancel)
			if _, err := a.Connect(ctx); err != nil {
				t.Fatal(err)
			}
			if a.idle != tc.want {
				t.Fatalf("idle after Connect = %v, want %v", a.idle, tc.want)
			}
		})
	}
}

// A Connect that fails leaves the adapter as if it had never been called, so the router's
// retry probes again and a server started later is picked up.
func TestConnectRetryAfterFailedProbe(t *testing.T) {
	stub := ocstub.New("")
	defer stub.Close()
	stub.SetHealthy(false)
	a, err := New(NewConfig(stub.URL(), ""))
	if err != nil {
		t.Fatal(err)
	}
	if ch, err := a.Connect(bg); err == nil || ch != nil {
		t.Fatalf("first Connect: want error and nil channel, got ch=%v err=%v", ch, err)
	}
	stub.SetHealthy(true)
	ctx, cancel := context.WithCancel(bg)
	defer cancel()
	ch, err := a.Connect(ctx)
	if err != nil || ch == nil {
		t.Fatalf("retry Connect: want a channel, got ch=%v err=%v", ch, err)
	}
	stub.Ask("s1", "p1")
	for got := recv(t, ch); got.Type != "permission.asked"; got = recv(t, ch) {
	}
}

func TestConnectRetryAfterRefusedVersion(t *testing.T) {
	stub := ocstub.New("")
	defer stub.Close()
	stub.SetVersion("1.18.32")
	a, err := New(NewConfig(stub.URL(), ""))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Connect(bg); err == nil || !strings.Contains(err.Error(), "not supported") {
		t.Fatalf("first Connect: want a version refusal, got %v", err)
	}
	stub.SetVersion("1.18.33")
	ctx, cancel := context.WithCancel(bg)
	defer cancel()
	if ch, err := a.Connect(ctx); err != nil || ch == nil {
		t.Fatalf("retry Connect: want a channel, got ch=%v err=%v", ch, err)
	}
}

func TestConnectAfterSuccessStillRefused(t *testing.T) {
	_, a, _ := connected(t, "")
	ch, err := a.Connect(bg)
	if ch != nil || err == nil || err.Error() != "opencode: Connect already called" {
		t.Fatalf("second Connect: want the already-called error, got ch=%v err=%v", ch, err)
	}
}

func TestConnectConcurrentStartsOnce(t *testing.T) {
	stub := ocstub.New("")
	defer stub.Close()
	a, err := New(NewConfig(stub.URL(), ""))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(bg)
	defer cancel()
	const n = 8
	var wins atomic.Int32
	var wg sync.WaitGroup
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if ch, err := a.Connect(ctx); err == nil && ch != nil {
				wins.Add(1)
			}
		}()
	}
	wg.Wait()
	if wins.Load() != 1 {
		t.Fatalf("%d Connect calls succeeded, want exactly 1", wins.Load())
	}
}
