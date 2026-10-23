package api

import (
	"fmt"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"tsukuru/node/internal/provider"
	"tsukuru/node/internal/schematest"
)

const messagesPath = "/api/v1/sessions/{session_id}/messages"

// dig walks nested maps of the parsed OpenAPI document; a missing step yields an empty map.
func dig(m any, path ...string) map[string]any {
	cur, _ := m.(map[string]any)
	for _, k := range path {
		cur, _ = cur[k].(map[string]any)
	}
	return cur
}

func TestMessagesOpenAPIDocumentsPath(t *testing.T) {
	doc := schematest.Doc(t)
	op := dig(doc, "paths", messagesPath, "get")
	if op == nil || op["security"] == nil {
		t.Fatalf("GET %s is not documented with security: %v", messagesPath, dig(doc, "paths", messagesPath))
	}
	var limit map[string]any
	params, _ := op["parameters"].([]any)
	for _, p := range params {
		if m := dig(p); m["name"] == "limit" {
			limit = m
		}
	}
	ls := dig(limit, "schema")
	if limit == nil || limit["in"] != "query" || limit["required"] != false || ls["type"] != "integer" ||
		ls["default"] != 50 || ls["minimum"] != 1 || ls["maximum"] != 200 {
		t.Errorf("limit parameter = %v, want an optional integer query param, default 50, min 1, max 200", limit)
	}
	for _, name := range []string{"MessagesResponse", "Message", "Part", "ToolCall"} {
		if s := dig(doc, "components", "schemas", name); s["additionalProperties"] != false {
			t.Errorf("%s: additionalProperties = %v, want false", name, s["additionalProperties"])
		}
	}
	enum := func(schema, prop string) []string {
		var out []string
		vs, _ := dig(doc, "components", "schemas", schema, "properties", prop)["enum"].([]any)
		for _, v := range vs {
			out = append(out, fmt.Sprint(v))
		}
		return out
	}
	if got := enum("Message", "role"); !slices.Equal(got, []string{"user", "assistant", "system", "other"}) {
		t.Errorf("Message.role enum = %v", got)
	}
	if got := enum("Part", "type"); !slices.Equal(got, []string{"text", "reasoning", "tool", "other"}) {
		t.Errorf("Part.type enum = %v", got)
	}
	req, _ := dig(doc, "components", "schemas", "Part")["required"].([]any)
	if !slices.Contains(req, any("truncated")) || slices.Contains(req, any("text")) || slices.Contains(req, any("tool")) {
		t.Errorf("Part.required = %v, want truncated but neither text nor tool", req)
	}
}

// a real 200 body with a text, a tool and a truncated part validates against MessagesResponse
func TestMessagesResponseMatchesSchema(t *testing.T) {
	g := newRig(t)
	g.one(
		provider.Part{Type: "text", Text: "hello"},
		provider.Part{Type: "tool", Tool: &provider.ToolCall{Name: "bash", Status: "completed", Input: `{"cmd":"ls"}`, Output: "ok"}},
		provider.Part{Type: "text", Text: strings.Repeat("x", 60<<10)},
		provider.Part{Type: "reasoning", Text: "thinking"})
	b, raw := g.transcript("/sessions/s1/messages")
	if !b.Messages[0].Parts[1].Truncated && !b.Messages[0].Parts[2].Truncated {
		t.Fatal("the fixture has no truncated part")
	}
	if err := schematest.Valid(t, "MessagesResponse", []byte(raw)); err != nil {
		t.Fatalf("body does not match MessagesResponse: %v\n%.300s", err, raw)
	}
	g.f.SetMessages("s1", nil) // a known empty session is valid too
	g.want(g.call("GET", "/sessions/s1/messages", ""), 200, "MessagesResponse")
}

// the route documents exactly the statuses it can emit: no 500, because the handler never touches the store
func TestMessagesEveryDocumentedStatusEmitted(t *testing.T) {
	g := newRig(t)
	g.msgs("s1", 1)
	emit := map[string]func() *httptest.ResponseRecorder{
		"200": func() *httptest.ResponseRecorder { return g.call("GET", "/sessions/s1/messages", "") },
		"400": func() *httptest.ResponseRecorder { return g.call("GET", "/sessions/s1/messages?limit=0", "") },
		"401": func() *httptest.ResponseRecorder {
			return g.call("GET", "/sessions/s1/messages", "", "Authorization", "")
		},
		"403": func() *httptest.ResponseRecorder {
			return g.call("GET", "/sessions/s1/messages", "", "Origin", "http://evil.com")
		},
		"404": func() *httptest.ResponseRecorder { return g.call("GET", "/sessions/nope/messages", "") },
		"502": func() *httptest.ResponseRecorder {
			g.f.MessagesErr = fmt.Errorf("boom")
			defer func() { g.f.MessagesErr = nil }()
			return g.call("GET", "/sessions/s1/messages", "")
		},
	}
	documented := dig(schematest.Doc(t), "paths", messagesPath, "get", "responses")
	for status, do := range emit {
		if documented[status] == nil {
			t.Errorf("status %s is emitted but not documented", status)
		}
		if got := fmt.Sprint(do().Code); got != status {
			t.Errorf("driving the route for %s answered %s", status, got)
		}
	}
	for status := range documented {
		if emit[status] == nil {
			t.Errorf("status %s is documented but never emitted", status)
		}
	}
}
