package events_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"tsukuru/node/internal/commands"
	"tsukuru/node/internal/events"
	"tsukuru/node/internal/provider"
	"tsukuru/node/internal/provider/fake"
	"tsukuru/node/internal/schematest"
)

var valid = schematest.Valid

func TestValidDocument(t *testing.T) {
	schematest.Schema(t, "Event")
	if v, _ := schematest.Doc(t)["openapi"].(string); !strings.HasPrefix(v, "3.1") {
		t.Fatalf("openapi = %q", v)
	}
	schematest.Schema(t, "CommandTransitionedPayload")
}

func TestLoopOutputValidates(t *testing.T) {
	ctx := context.Background()
	st, _ := events.Open(":memory:")
	defer st.Close()
	fk := fake.New()
	ch, _ := fk.Connect(ctx)
	svc := commands.New(st, fk, func() time.Time { return time.Unix(0, 0) })
	fk.Emit(provider.Event{Type: provider.PermissionAsked, SessionID: "s1", PermissionID: "p1"})
	if err := svc.Ingest(ctx, <-ch); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.ApproveKeyed(ctx, "k-approve", "p1", provider.Once); err != nil { // REQUESTED carries the key
		t.Fatal(err)
	}
	drain := func() {
		for len(ch) > 0 {
			if err := svc.Ingest(ctx, <-ch); err != nil {
				t.Fatal(err)
			}
		}
	}
	drain()
	if _, _, err := svc.PromptKeyed(ctx, "k-prompt", "s1", "hello"); err != nil { // node.prompt carries the key, then busy and asked p-1
		t.Fatal(err)
	}
	drain()
	fk.OnPrompt = func(fake.Call) ([]provider.Event, error) { return nil, errors.New("boom") }
	if err := svc.Prompt(ctx, "s1", "again"); !errors.Is(err, commands.ErrProvider) { // node.prompt, node.error
		t.Fatalf("failing Prompt = %v, want ErrProvider", err)
	}
	if _, _, err := svc.AbortKeyed(ctx, "k-abort", "s1"); err != nil { // node.abort carries the key, then session.error, idle, replied p-1
		t.Fatal(err)
	}
	drain()
	evs, _ := st.Read(ctx, 0)
	seen := map[string]bool{}
	keyed := 0
	for _, e := range evs {
		seen[e.Type] = true
		if strings.Contains(string(e.Payload), `"idempotency_key"`) {
			keyed++
		}
		b, _ := json.Marshal(e)
		if err := valid(t, "Event", b); err != nil {
			t.Fatalf("seq %d: %v", e.Seq, err)
		}
	}
	for _, typ := range []string{"command.transitioned", "provider.permission.asked", "provider.permission.replied",
		"provider.session.status", "provider.session.error", "node.prompt", "node.abort", "node.error"} {
		if !seen[typ] {
			t.Errorf("event type %s never produced (seen %v)", typ, seen)
		}
	}
	if keyed != 3 { // REQUESTED, node.prompt, node.abort: the three keyed first rows, each schema-valid above
		t.Errorf("%d rows carry idempotency_key, want 3", keyed)
	}
}

func TestMissingFieldFails(t *testing.T) {
	if valid(t, "Event", []byte(`{"ts":"t","type":"command.transitioned","payload":{}}`)) == nil {
		t.Fatal("event without seq validated")
	}
}

func TestFailedNeedsErrorCode(t *testing.T) {
	base := `{"command_id":"c","kind":"reply_permission","state":"FAILED","permission_id":"p"`
	if valid(t, "CommandTransitionedPayload", []byte(base+`}`)) == nil {
		t.Fatal("FAILED without error details validated")
	}
	if err := valid(t, "CommandTransitionedPayload", []byte(base+`,"error_code":"x","error_message":"y"}`)); err != nil {
		t.Fatal(err)
	}
}

func event(typ, payload string) []byte {
	return []byte(`{"seq":1,"ts":"t","type":"` + typ + `","payload":` + payload + `}`)
}

// branches maps every Event type to a payload its own branch accepts.
var branches = map[string]string{
	"command.transitioned":        `{"command_id":"c","kind":"reply_permission","state":"ACCEPTED","permission_id":"p"}`,
	"provider.permission.asked":   `{"session_id":"s","permission_id":"p","raw":{}}`,
	"provider.permission.replied": `{"session_id":"s","permission_id":"p","raw":{}}`,
	"provider.session.status":     `{"session_id":"s","raw":{"status":{"type":"busy"}}}`,
	"provider.session.error":      `{"session_id":"s","raw":{}}`,
	"node.prompt":                 `{"session_id":"s","text":"hi"}`,
	"node.abort":                  `{"session_id":"s"}`,
	"node.error":                  `{"op":"prompt","session_id":"s","message":"boom"}`,
}

func TestEventBranchesValid(t *testing.T) {
	if len(branches) != 8 {
		t.Fatalf("%d branches, want 8", len(branches))
	}
	for typ, payload := range branches {
		if err := valid(t, "Event", event(typ, payload)); err != nil {
			t.Errorf("%s: %v", typ, err)
		}
	}
}

// The first prompt of a session the Node created names the Tsukuru project it was created in.
func TestNodePromptCarriesCreatedProject(t *testing.T) {
	if err := valid(t, "Event", event("node.prompt", `{"session_id":"s","text":"hi","project":"prj-1","idempotency_key":"k"}`)); err != nil {
		t.Fatalf("node.prompt with project: %v", err)
	}
	if valid(t, "Event", event("node.prompt", `{"session_id":"s","text":"hi","project":""}`)) == nil {
		t.Fatal("node.prompt accepted an empty project")
	}
}

func TestEventIsOneOf(t *testing.T) {
	schemas, _ := schematest.Doc(t)["components"].(map[string]any)["schemas"].(map[string]any)
	ev, _ := schemas["Event"].(map[string]any)
	if oneOf, _ := ev["oneOf"].([]any); len(oneOf) != 8 {
		t.Fatalf("oneOf has %d branches, want 8", len(oneOf))
	}
	disc, _ := ev["discriminator"].(map[string]any)
	mapping, _ := disc["mapping"].(map[string]any)
	if disc["propertyName"] != "type" || len(mapping) != 8 {
		t.Fatalf("discriminator = %v", disc)
	}
	for typ := range branches {
		ref, ok := mapping[typ].(string)
		if !ok {
			t.Errorf("no discriminator mapping for %s", typ)
			continue
		}
		if _, ok := schemas[strings.TrimPrefix(ref, "#/components/schemas/")]; !ok {
			t.Errorf("%s maps to missing component %s", typ, ref)
		}
	}
}

func TestUnknownTypeFails(t *testing.T) {
	if valid(t, "Event", event("node.bogus", `{"session_id":"s"}`)) == nil {
		t.Fatal("unknown type validated")
	}
}

// the key is declared on the three origin payloads only, and holds one shared pattern
func TestIdempotencyKeyBranches(t *testing.T) {
	keyed := func(typ, key string) error {
		k, _ := json.Marshal(key)
		p := branches[typ]
		return valid(t, "Event", event(typ, p[:len(p)-1]+`,"idempotency_key":`+string(k)+`}`))
	}
	for _, typ := range []string{"command.transitioned", "node.prompt", "node.abort"} {
		for _, key := range []string{"k-1", "~", "!", strings.Repeat("a", 255)} {
			if err := keyed(typ, key); err != nil {
				t.Errorf("%s with key %.20q: %v", typ, key, err)
			}
		}
		for name, key := range map[string]string{"256 chars": strings.Repeat("a", 256), "empty": "", "space": "a b",
			"tab": "a\tb", "non-ASCII": "é", "DEL": "a\x7fb"} {
			if keyed(typ, key) == nil {
				t.Errorf("%s with a %s key validated", typ, name)
			}
		}
	}
	for _, typ := range []string{"node.error", "provider.session.status", "provider.permission.asked",
		"provider.permission.replied", "provider.session.error"} {
		if keyed(typ, "k-1") == nil {
			t.Errorf("%s accepted an idempotency_key", typ)
		}
	}
}

func TestWrongBranchFails(t *testing.T) {
	for name, raw := range map[string][]byte{
		"node.prompt with a permission_id-only payload": event("node.prompt", `{"permission_id":"p"}`),
		"node.prompt without text":                      event("node.prompt", `{"session_id":"s"}`),
		"session.status without session_id":             event("provider.session.status", `{"raw":{}}`),
		"node.abort payload with an extra field":        event("node.abort", `{"session_id":"s","text":"x"}`),
		"node.error with an unknown op":                 event("node.error", `{"op":"reply","session_id":"s","message":"m"}`),
		"envelope with an extra top-level field":        []byte(`{"seq":1,"ts":"t","type":"node.abort","extra":1,"payload":{"session_id":"s"}}`),
		"valid node.abort without seq":                  []byte(`{"ts":"t","type":"node.abort","payload":{"session_id":"s"}}`),
	} {
		if valid(t, "Event", raw) == nil {
			t.Errorf("%s: validated", name)
		}
	}
}
