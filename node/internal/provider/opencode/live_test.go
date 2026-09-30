package opencode

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"tsukuru/node/internal/config"
	"tsukuru/node/internal/provider"
)

// TestLive is a manual smoke test against a real OpenCode (>= MinVersion) with a
// configured model; it never runs in CI:
//
//	TSUKURU_OPENCODE_LIVE=1 go test ./internal/provider/opencode -run Live -v
//
// TSUKURU_OPENCODE_URL and TSUKURU_OPENCODE_PASSWORD are honored. It answers the
// design's open question: does /event deliver the events of a session created
// through the API, and does Abort release its pending permission?
func TestLive(t *testing.T) {
	if os.Getenv("TSUKURU_OPENCODE_LIVE") != "1" {
		t.Skip("set TSUKURU_OPENCODE_LIVE=1 to run against a real OpenCode")
	}
	a, err := New(NewConfig(config.OpenCodeURL(), config.OpenCodePassword()))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(bg, 2*time.Minute)
	defer cancel()
	ch, err := a.Connect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	sid, err := a.CreateSession(ctx, []Rule{{Permission: "bash", Pattern: "*", Action: "ask"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.SendPrompt(ctx, sid, "Run the shell command `echo tsukuru` with the bash tool and report its output."); err != nil {
		t.Fatal(err)
	}
	await := func(what string, match func(provider.Event) bool) provider.Event {
		t.Helper()
		for {
			select {
			case ev, ok := <-ch:
				if !ok {
					t.Fatalf("channel closed while waiting for %s", what)
				}
				t.Logf("event %s session=%s permission=%s", ev.Type, ev.SessionID, ev.PermissionID)
				if ev.SessionID == sid && match(ev) {
					return ev
				}
			case <-ctx.Done():
				t.Fatalf("timed out waiting for %s", what)
			}
		}
	}
	ev := await("permission.asked", func(ev provider.Event) bool { return ev.Type == provider.PermissionAsked })
	if err := a.Abort(ctx, sid); err != nil {
		t.Fatal(err)
	}
	await("the aborted run to end", func(ev provider.Event) bool {
		return ev.Type == provider.SessionError || strings.Contains(string(ev.Raw), `"idle"`)
	})
	t.Logf("permission %s on %s was asked over /event and released by Abort", ev.PermissionID, sid)
}
