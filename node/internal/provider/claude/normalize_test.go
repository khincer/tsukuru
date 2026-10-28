package claude

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// normRaw normalizes one can_use_tool request body and decodes the Raw as a loose map, the way
// the web reads it.
func normRaw(t *testing.T, request string) (json.RawMessage, map[string]any) {
	t.Helper()
	raw, err := normalizeAsk("", json.RawMessage(request))
	if err != nil {
		t.Fatalf("normalizeAsk: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("Raw is not a JSON object: %v\n%s", err, raw)
	}
	return raw, m
}

// resourcesOf returns the "resources" array, or nil when the key is absent.
func resourcesOf(t *testing.T, m map[string]any) []string {
	t.Helper()
	v, ok := m["resources"]
	if !ok {
		return nil
	}
	items, ok := v.([]any)
	if !ok {
		t.Fatalf("resources is %T, want an array", v)
	}
	out := make([]string, 0, len(items))
	for _, it := range items {
		s, ok := it.(string)
		if !ok {
			t.Fatalf("resource %v is %T, want a string", it, it)
		}
		out = append(out, s)
	}
	return out
}

func TestNormalizeBash(t *testing.T) {
	input := `{"command":"rm -rf build && ls","description":"clean"}`
	raw, m := normRaw(t, `{"subtype":"can_use_tool","tool_name":"Bash","input":`+input+`}`)
	if m["action"] != "Bash" || m["tool_name"] != "Bash" {
		t.Fatalf("action/tool_name = %v/%v, want Bash", m["action"], m["tool_name"])
	}
	if got := resourcesOf(t, m); !reflect.DeepEqual(got, []string{"rm -rf build && ls"}) {
		t.Fatalf("resources = %q, want the command line", got)
	}
	if !strings.Contains(string(raw), `"input":`+input) {
		t.Fatalf("input not preserved verbatim:\n%s", raw)
	}
	// The command is data for a human to read: HTML escaping would only make it harder to check.
	if !strings.Contains(string(raw), "build && ls") {
		t.Fatalf("Raw escapes the command text:\n%s", raw)
	}
}

func TestNormalizeReadWriteEditMultiEdit(t *testing.T) {
	win := `C:\proj\a.go`
	for _, tool := range []string{"Read", "Write", "Edit", "MultiEdit"} {
		t.Run(tool, func(t *testing.T) {
			req, _ := json.Marshal(map[string]any{
				"tool_name": tool,
				"input":     map[string]any{"file_path": win, "old_string": "a", "new_string": "b"},
			})
			_, m := normRaw(t, string(req))
			if m["action"] != tool {
				t.Fatalf("action = %v, want %s", m["action"], tool)
			}
			if got := resourcesOf(t, m); !reflect.DeepEqual(got, []string{win}) {
				t.Fatalf("resources = %q, want the Windows path verbatim", got)
			}
		})
	}
}

func TestNormalizeNotebookEdit(t *testing.T) {
	_, m := normRaw(t, `{"tool_name":"NotebookEdit","input":{"notebook_path":"C:\\nb\\x.ipynb","file_path":"ignored","new_source":"1"}}`)
	if got := resourcesOf(t, m); !reflect.DeepEqual(got, []string{`C:\nb\x.ipynb`}) {
		t.Fatalf("resources = %q, want [notebook_path]", got)
	}
}

func TestNormalizeGlobGrep(t *testing.T) {
	cases := []struct {
		name, tool, input string
		want              []string
	}{
		{"glob path and pattern", "Glob", `{"path":"C:\\proj","pattern":"**/*.go"}`, []string{`C:\proj`, "**/*.go"}},
		{"glob pattern only", "Glob", `{"pattern":"**/*.go"}`, []string{"**/*.go"}},
		{"grep path and pattern", "Grep", `{"path":"/src","pattern":"TODO"}`, []string{"/src", "TODO"}},
		{"grep empty path is unset", "Grep", `{"path":"","pattern":"TODO"}`, []string{"TODO"}},
		{"grep nothing", "Grep", `{}`, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, m := normRaw(t, `{"tool_name":"`+tc.tool+`","input":`+tc.input+`}`)
			if got := resourcesOf(t, m); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("resources = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestNormalizeWebFetchWebSearch(t *testing.T) {
	_, m := normRaw(t, `{"tool_name":"WebFetch","input":{"url":"https://example.com/a?b=1","prompt":"p"}}`)
	if got := resourcesOf(t, m); !reflect.DeepEqual(got, []string{"https://example.com/a?b=1"}) {
		t.Fatalf("WebFetch resources = %q", got)
	}
	_, m = normRaw(t, `{"tool_name":"WebSearch","input":{"query":"go json escape"}}`)
	if got := resourcesOf(t, m); !reflect.DeepEqual(got, []string{"go json escape"}) {
		t.Fatalf("WebSearch resources = %q", got)
	}
}

func TestNormalizeMcpAndUnknownToolEmptyResources(t *testing.T) {
	// The input even carries the keys known tools use: the tool NAME decides, so an MCP tool
	// never gets a command or a path invented for it.
	input := `{"command":"x","file_path":"y","path":"z","url":"u"}`
	for _, tool := range []string{"mcp__x", "mcp__github__create_issue", "Task", "SomeFutureTool"} {
		t.Run(tool, func(t *testing.T) {
			raw, m := normRaw(t, `{"tool_name":"`+tool+`","input":`+input+`}`)
			if m["action"] != tool {
				t.Fatalf("action = %v, want the tool name", m["action"])
			}
			if _, ok := m["resources"]; ok {
				t.Fatalf("resources must be absent for %s:\n%s", tool, raw)
			}
			if !strings.Contains(string(raw), `"input":`+input) {
				t.Fatalf("input not preserved:\n%s", raw)
			}
		})
	}
}

func TestNormalizeMissingOrBadToolNameHasNullAction(t *testing.T) {
	for _, req := range []string{`{"input":{"command":"ls"}}`, `{"tool_name":7,"input":{}}`, `{"tool_name":"","input":{}}`} {
		raw, m := normRaw(t, req)
		if v, ok := m["action"]; !ok || v != nil {
			t.Fatalf("action must be present and null for %s, got %v (%v)\n%s", req, v, ok, raw)
		}
	}
}

func TestNormalizeInputOver64KiBTruncated(t *testing.T) {
	// A raw input of exactly the cap is kept; one byte more is omitted and flagged.
	const frame = `{"command":""}`
	build := func(n int) string { return `{"command":"` + strings.Repeat("a", n) + `"}` }

	atCap := build(maxInputBytes - len(frame))
	if len(atCap) != maxInputBytes {
		t.Fatalf("test input is %d bytes, want %d", len(atCap), maxInputBytes)
	}
	_, m := normRaw(t, `{"tool_name":"Bash","input":`+atCap+`}`)
	if _, ok := m["input"]; !ok {
		t.Fatalf("input of exactly %d bytes must be kept", maxInputBytes)
	}
	if _, ok := m["input_truncated"]; ok {
		t.Fatalf("input_truncated must be absent at the cap")
	}

	over := build(maxInputBytes - len(frame) + 1)
	_, m = normRaw(t, `{"tool_name":"Bash","input":`+over+`}`)
	if _, ok := m["input"]; ok {
		t.Fatalf("input over %d bytes must be omitted", maxInputBytes)
	}
	if m["input_truncated"] != true {
		t.Fatalf("input_truncated = %v, want true", m["input_truncated"])
	}
	// The action and the command are still what the human decides on.
	if m["action"] != "Bash" || len(resourcesOf(t, m)) != 1 {
		t.Fatalf("action/resources lost on truncation: %v %v", m["action"], m["resources"])
	}
}

func TestNormalizeKeepsNativeIdsBlockedPathDescription(t *testing.T) {
	req := `{"subtype":"can_use_tool","tool_name":"Bash","input":{"command":"ls"},` +
		`"tool_use_id":"toolu_01","blocked_path":"C:\\proj\\secret","description":"List files",` +
		`"display_name":"Run shell","permission_suggestions":[{"type":"addRules","behavior":"allow","destination":"session","rules":[{"toolName":"Bash"}]}]}`
	raw, err := normalizeAsk("req-9", json.RawMessage(req))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{
		"tool_use_id":            `"toolu_01"`,
		"request_id":             `"req-9"`,
		"blocked_path":           `"C:\\proj\\secret"`,
		"description":            `"List files"`,
		"display_name":           `"Run shell"`,
		"permission_suggestions": `[{"type":"addRules","behavior":"allow","destination":"session","rules":[{"toolName":"Bash"}]}]`,
	} {
		if got := string(m[key]); got != want {
			t.Errorf("%s = %s, want %s", key, got, want)
		}
	}
	// The live CLI sends no decision_reason: it is copied only when present, never invented.
	if _, ok := m["decision_reason"]; ok {
		t.Errorf("decision_reason invented when absent:\n%s", raw)
	}
	raw, err = normalizeAsk("", json.RawMessage(`{"tool_name":"Bash","input":{},"decision_reason":"rule says ask"}`))
	if err != nil {
		t.Fatal(err)
	}
	m = nil
	_ = json.Unmarshal(raw, &m)
	if got := string(m["decision_reason"]); got != `"rule says ask"` {
		t.Errorf("decision_reason = %s, want it copied", got)
	}
	if _, ok := m["request_id"]; ok {
		t.Errorf("request_id must be absent when the caller has none")
	}
}

func TestNormalizeAbsentOptionalFieldsAreOmitted(t *testing.T) {
	raw, _ := normRaw(t, `{"tool_name":"Read","input":{"file_path":"/a"}}`)
	for _, key := range []string{"tool_use_id", "blocked_path", "description", "display_name", "permission_suggestions", "decision_reason", "input_truncated"} {
		if strings.Contains(string(raw), `"`+key+`"`) {
			t.Errorf("%s must be omitted when the request has none:\n%s", key, raw)
		}
	}
}

func TestNormalizeMalformedRequestErrorsWithoutEchoing(t *testing.T) {
	for _, req := range []string{``, `not json SECRET-TOKEN`, `[1,2]`, `"SECRET-TOKEN"`} {
		raw, err := normalizeAsk("", json.RawMessage(req))
		if err == nil || raw != nil {
			t.Fatalf("request %q: got (%s, %v), want an error and no Raw", req, raw, err)
		}
		if strings.Contains(err.Error(), "SECRET") {
			t.Fatalf("error echoes the request: %v", err)
		}
	}
}

func TestNormalizeNonObjectInputKeptWithoutResources(t *testing.T) {
	raw, m := normRaw(t, `{"tool_name":"Bash","input":"ls"}`)
	if _, ok := m["resources"]; ok {
		t.Fatalf("a non-object input has no command to name:\n%s", raw)
	}
	if m["input"] != "ls" {
		t.Fatalf("input = %v, want it preserved", m["input"])
	}
}
