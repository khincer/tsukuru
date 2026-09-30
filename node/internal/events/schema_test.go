package events_test

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"go.yaml.in/yaml/v3"

	"tsukuru/node/internal/commands"
	"tsukuru/node/internal/events"
	"tsukuru/node/internal/provider"
	"tsukuru/node/internal/provider/fake"
)

var doc map[string]any

func schema(t *testing.T, name string) *jsonschema.Schema {
	t.Helper()
	if doc == nil {
		b, err := os.ReadFile("../../../protocol/openapi.yaml")
		if err != nil {
			t.Fatal(err)
		}
		if err := yaml.Unmarshal(b, &doc); err != nil {
			t.Fatal(err)
		}
	}
	j, _ := json.Marshal(doc)
	inst, err := jsonschema.UnmarshalJSON(strings.NewReader(string(j)))
	if err != nil {
		t.Fatal(err)
	}
	c := jsonschema.NewCompiler()
	if err := c.AddResource("mem://openapi.json", inst); err != nil {
		t.Fatal(err)
	}
	s, err := c.Compile("mem://openapi.json#/components/schemas/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func valid(t *testing.T, name string, raw []byte) error {
	t.Helper()
	v, err := jsonschema.UnmarshalJSON(strings.NewReader(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	return schema(t, name).Validate(v)
}

func TestValidDocument(t *testing.T) {
	schema(t, "Event")
	if v, _ := doc["openapi"].(string); !strings.HasPrefix(v, "3.1") {
		t.Fatalf("openapi = %q", v)
	}
	schema(t, "CommandTransitionedPayload")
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
	if _, err := svc.Approve(ctx, "p1", provider.Once); err != nil {
		t.Fatal(err)
	}
	for len(ch) > 0 {
		if err := svc.Ingest(ctx, <-ch); err != nil {
			t.Fatal(err)
		}
	}
	evs, _ := st.Read(ctx, 0)
	if len(evs) < 8 {
		t.Fatalf("only %d events", len(evs))
	}
	for _, e := range evs {
		b, _ := json.Marshal(e)
		if err := valid(t, "Event", b); err != nil {
			t.Fatalf("seq %d: %v", e.Seq, err)
		}
		switch e.Type {
		case "command.transitioned":
			if err := valid(t, "CommandTransitionedPayload", e.Payload); err != nil {
				t.Fatalf("seq %d: %v", e.Seq, err)
			}
		case "provider.permission.asked":
			if err := valid(t, "PermissionAskedPayload", e.Payload); err != nil {
				t.Fatalf("seq %d: %v", e.Seq, err)
			}
		}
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
