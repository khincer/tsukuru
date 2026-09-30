package opencode

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"runtime"
	"strings"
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

func TestVersionOK(t *testing.T) {
	for v, want := range map[string]bool{
		"1.18.33": true, "1.18.34": true, "1.19.0": true, "2.0.0": true, "1.100.0": true,
		"1.18.32": false, "1.9.99": false, "0.99.99": false,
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
		got := tr.resync([]perm{{"per_2", "s1"}, {"per_1", "s1"}}, st(map[string]string{"s2": "busy", "s1": "retry"}))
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
		got := render(tr.resync(nil, st(nil)))
		want := []string{"permission.replied|s1|per_1", "session.status|s1|"}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("got %q want %q", got, want)
		}
		if ev := tr.resync(nil, st(nil)); len(ev) != 0 {
			t.Fatalf("second resync must dedupe, got %v", render(ev))
		}
	})
	t.Run("idle is synthesized with status idle", func(t *testing.T) {
		tr := newTracker()
		run(tr, stat("s1", "busy"))
		evs := tr.resync(nil, st(map[string]string{"s1": "idle"}))
		if len(evs) != 1 || !strings.Contains(string(evs[0].Raw), `"idle"`) {
			t.Fatalf("got %v", evs)
		}
	})
	t.Run("unchanged state emits nothing", func(t *testing.T) {
		tr := newTracker()
		run(tr, asked("per_1", "s1"), stat("s1", "busy"))
		if evs := tr.resync([]perm{{"per_1", "s1"}}, st(map[string]string{"s1": "busy"})); len(evs) != 0 {
			t.Fatalf("got %v", render(evs))
		}
	})
	t.Run("frames after a resync are deduped against it", func(t *testing.T) {
		tr := newTracker()
		tr.resync([]perm{{"per_1", "s1"}}, st(map[string]string{"s1": "busy"}))
		if got := run(tr, asked("per_1", "s1"), stat("s1", "busy")); len(got) != 0 {
			t.Fatalf("got %q", got)
		}
	})
}

// connected starts a stub and a connected adapter; both shut down with the test.
func connected(t *testing.T, pw string) (*ocstub.Stub, *Adapter, <-chan provider.Event) {
	t.Helper()
	stub := ocstub.New(pw)
	t.Cleanup(stub.Close)
	a, err := New(NewConfig(stub.URL(), pw))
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
	tests := []struct {
		name, serverPW, clientPW, version string
		healthy                           bool
		contains                          string
	}{
		{"wrong password", "right", "s3cret-wrong", "1.18.33", true, "401"},
		{"missing password", "right", "", "1.18.33", true, "401"},
		{"old version", "", "", "1.18.32", true, MinVersion},
		{"unparsable version", "", "", "dev", true, MinVersion},
		{"unhealthy", "", "", "1.18.33", false, "unhealthy"},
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
			if !strings.Contains(err.Error(), tc.contains) {
				t.Errorf("error %q lacks %q", err, tc.contains)
			}
			if tc.clientPW != "" && strings.Contains(err.Error(), tc.clientPW) {
				t.Errorf("error leaks the password: %v", err)
			}
		})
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
	for n := runtime.NumGoroutine(); n > base; n = runtime.NumGoroutine() {
		select {
		case <-time.After(2 * time.Second):
			t.Fatalf("goroutines %d > baseline %d", n, base)
		default:
			time.Sleep(10 * time.Millisecond)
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
	id, err := a.CreateSession(bg, []Rule{{Permission: "bash", Pattern: "*", Action: "ask"}})
	if err != nil || id == "" {
		t.Fatalf("id %q err %v", id, err)
	}
	want := `{"permission":[{"permission":"bash","pattern":"*","action":"ask"}]}`
	if got := stub.Sessions(); len(got) != 1 || strings.ReplaceAll(got[0], "\n", "") != want {
		t.Fatalf("stub saw %q, want %q", got, want)
	}
}
