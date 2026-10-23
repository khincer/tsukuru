package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"testing"
)

// Method expressions on the interface: dropping either truth query turns these
// two lines into a compile error, which is the point of this file.
var (
	_ func(Provider, context.Context) ([]string, error)                             = Provider.UnresolvedPermissions
	_ func(Provider, context.Context) (map[string]string, error)                    = Provider.SessionStatusMap
	_ func(Provider, context.Context, []string) (map[string]json.RawMessage, error) = Provider.SessionErrors
	_ func(Provider, context.Context, string, int) ([]Message, error)               = Provider.Messages
)

// TestProviderFullSurface pins the contract's method set: the operational calls
// plus the truth queries startup recovery needs.
func TestProviderFullSurface(t *testing.T) {
	tp := reflect.TypeFor[Provider]()
	for _, m := range []string{"Connect", "ReplyPermission", "SendPrompt", "Abort", "Sessions",
		"UnresolvedPermissions", "SessionStatusMap", "SessionErrors", "Messages"} {
		if _, ok := tp.MethodByName(m); !ok {
			t.Errorf("Provider has no method %s", m)
		}
	}
}

// ErrAlreadyResolved must stay a sentinel: wrapped by a provider, errors.Is still finds it.
func TestErrAlreadyResolvedSentinel(t *testing.T) {
	wrapped := fmt.Errorf("opencode: POST /permission/per_1/reply: status 404: %w", ErrAlreadyResolved)
	if !errors.Is(wrapped, ErrAlreadyResolved) {
		t.Errorf("errors.Is(%v, ErrAlreadyResolved) = false", wrapped)
	}
}

// The transcript types are the wire shape the API serves: keys are pinned, and the
// optional ones vanish when empty.
func TestMessageJSONShape(t *testing.T) {
	full, err := json.Marshal(Message{ID: "m1", Role: "assistant", Time: 7, Parts: []Part{
		{Type: "text", Text: "hi", Truncated: true},
		{Type: "tool", Tool: &ToolCall{Name: "bash", Status: "completed", Input: "{}", Output: "ok"}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"id":"m1","role":"assistant","time":7,"parts":[` +
		`{"type":"text","text":"hi","truncated":true},` +
		`{"type":"tool","tool":{"name":"bash","status":"completed","input":"{}","output":"ok"},"truncated":false}]}`
	if string(full) != want {
		t.Errorf("Message JSON =\n%s\nwant\n%s", full, want)
	}
	other, err := json.Marshal(Part{Type: "other"})
	if err != nil {
		t.Fatal(err)
	}
	if string(other) != `{"type":"other","truncated":false}` {
		t.Errorf("empty Part JSON = %s; text and tool must be omitted", other)
	}
}

func TestErrSessionNotFoundIs(t *testing.T) {
	wrapped := fmt.Errorf("opencode: GET /session/s1/message: %w", ErrSessionNotFound)
	if !errors.Is(wrapped, ErrSessionNotFound) {
		t.Errorf("errors.Is(%v, ErrSessionNotFound) = false", wrapped)
	}
	if errors.Is(ErrSessionNotFound, ErrAlreadyResolved) {
		t.Error("ErrSessionNotFound must be its own sentinel")
	}
}
