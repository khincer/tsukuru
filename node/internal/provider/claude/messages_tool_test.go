package claude

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"tsukuru/node/internal/provider"
)

func toolUse(id, name string, input any) map[string]any {
	return map[string]any{"type": "tool_use", "id": id, "name": name, "input": input}
}

func toolResult(id string, content any, isErr bool) map[string]any {
	p := map[string]any{"type": "tool_result", "tool_use_id": id, "content": content}
	if isErr {
		p["is_error"] = true
	}
	return p
}

func toolOf(name, status, input, output string) provider.Part {
	return provider.Part{Type: "tool", Tool: &provider.ToolCall{Name: name, Status: status, Input: input, Output: output}}
}

// A result in a later user entry fills the part its tool_use_id names:
// completed, or error when is_error is set. Both calls live in one message.
func TestMessagesToolPairCompletedAndError(t *testing.T) {
	s, _ := msgRoot(t,
		userLine(t, "u1", 1, "run both", nil),
		asstLine(t, "m1", "a1", 2, text("on it"),
			toolUse("toolu_1", "Bash", map[string]any{"command": "ls"}),
			toolUse("toolu_2", "Read", map[string]any{"file_path": "nope.txt"})),
		userLine(t, "r1", 3, []any{toolResult("toolu_2", "not found", true), toolResult("toolu_1", "a\nb", false)}, nil),
		asstLine(t, "m2", "a2", 4, text("done")),
	)
	got := getMessages(t, s, 10)
	want := []provider.Message{
		{ID: "u1", Role: "user", Time: tsMs(1), Parts: []provider.Part{{Type: "text", Text: "run both"}}},
		{ID: "m1", Role: "assistant", Time: tsMs(2), Parts: []provider.Part{
			{Type: "text", Text: "on it"},
			toolOf("Bash", "completed", `{"command":"ls"}`, "a\nb"),
			toolOf("Read", "error", `{"file_path":"nope.txt"}`, "not found"),
		}},
		{ID: "m2", Role: "assistant", Time: tsMs(4), Parts: []provider.Part{{Type: "text", Text: "done"}}},
	}
	if !reflect.DeepEqual(got, want) {
		gb, _ := json.Marshal(got)
		wb, _ := json.Marshal(want)
		t.Fatalf("messages = %s\nwant     %s", gb, wb)
	}
}

// A tool_use with no result (still running, or the session ended) stays pending
// with empty output. A tool_use-only assistant entry is a message.
func TestMessagesToolUseWithoutResultPending(t *testing.T) {
	s, _ := msgRoot(t,
		asstLine(t, "m1", "a1", 1, toolUse("toolu_1", "Bash", map[string]any{"command": "sleep 9"})),
	)
	got := getMessages(t, s, 10)
	want := []provider.Part{toolOf("Bash", "pending", `{"command":"sleep 9"}`, "")}
	if len(got) != 1 || !reflect.DeepEqual(got[0].Parts, want) {
		t.Fatalf("messages = %+v; want one assistant message with a pending tool part", got)
	}
}

// A result whose tool_use fell out of the window is dropped: no message, no
// panic, and nothing else changes. A result for an id never seen is dropped too.
func TestMessagesEvictedPairingPruned(t *testing.T) {
	s, _ := msgRoot(t,
		asstLine(t, "m1", "a1", 1, toolUse("toolu_1", "Bash", map[string]any{"command": "ls"})),
		userLine(t, "u1", 2, "next", nil),
		userLine(t, "r1", 3, []any{toolResult("toolu_1", "late", false), toolResult("toolu_x", "stranger", false)}, nil),
	)
	got := getMessages(t, s, 1)
	if want := []string{"user[text:next]"}; !reflect.DeepEqual(shape(got), want) {
		t.Fatalf("shape = %v; want %v", shape(got), want)
	}
	if b, _ := json.Marshal(got); strings.Contains(string(b), "late") || strings.Contains(string(b), "stranger") {
		t.Fatalf("a result without its tool part leaked: %s", b)
	}
}

// The tool_use_id index holds only parts of messages still inside the window,
// so a long transcript of tool calls keeps the index (and memory) bounded.
func TestMessagesEvictedPairingIndexBounded(t *testing.T) {
	r := newMessageRing(2)
	for i := 0; i < 50; i++ {
		id := "toolu_" + string(rune('A'+i%26)) + string(rune('a'+i/26))
		var e lineEntry
		e.Type, e.UUID = "assistant", "a"+id
		e.Message.ID = "m" + id
		e.Message.Content = json.RawMessage(`[{"type":"tool_use","id":"` + id + `","name":"Bash","input":{}}]`)
		r.add(e)
	}
	if len(r.list) != 2 || len(r.tools) != 2 {
		t.Fatalf("window = %d messages, %d indexed tool parts; want 2 and 2", len(r.list), len(r.tools))
	}
}

// A user entry that only carries tool results is never a user message; when it
// also carries text, the message holds that text and no tool part.
func TestMessagesToolResultNeverUserMessage(t *testing.T) {
	s, _ := msgRoot(t,
		asstLine(t, "m1", "a1", 1, toolUse("toolu_1", "Bash", map[string]any{}), toolUse("toolu_2", "Bash", map[string]any{})),
		userLine(t, "r1", 2, []any{toolResult("toolu_1", "one", false), toolResult("toolu_2", "two", true)}, nil),
		userLine(t, "r2", 3, []any{toolResult("toolu_gone", "orphan", false)}, nil),
		userLine(t, "r3", 4, []any{toolResult("toolu_1", []any{}, false)}, nil),
		userLine(t, "u1", 5, []any{text("and also")}, nil),
	)
	got := getMessages(t, s, 10)
	if want := []string{"assistant[tool:|tool:]", "user[text:and also]"}; !reflect.DeepEqual(shape(got), want) {
		t.Fatalf("shape = %v; want %v", shape(got), want)
	}
	if got[0].Parts[0].Tool.Output != "one" || got[0].Parts[1].Tool.Status != "error" {
		t.Fatalf("assistant parts = %+v %+v", got[0].Parts[0].Tool, got[0].Parts[1].Tool)
	}
}

// Input is the raw JSON as written (spacing and key order kept, a missing input
// is empty); output is text: a string as is, a block list as its text blocks
// joined by a newline, images dropped with their base64.
func TestMessagesToolInputRawJSONStringOutputText(t *testing.T) {
	const marker = "BASE64-MARKER-BBBB"
	image := map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/png", "data": marker}}
	rawUse := `{"type":"assistant","sessionId":"` + fxA + `","uuid":"a1","isSidechain":false,"timestamp":"` + tsAt(1) +
		`","message":{"id":"m1","role":"assistant","content":[` +
		`{"type":"tool_use","id":"toolu_1","name":"Edit","input":{"z": 1,  "a": [1, 2], "n": {"k": "v"}}},` +
		`{"type":"tool_use","id":"toolu_2","name":"Noop"},` +
		`{"type":"tool_use","id":"toolu_3","name":"Shot","input":{}},` +
		`{"type":"tool_use","id":"toolu_4","name":"Quiet","input":{}}]}}` + "\n"
	s, _ := msgRoot(t,
		rawUse,
		userLine(t, "r1", 2, []any{
			toolResult("toolu_1", []any{text("first"), image, map[string]any{"type": "text", "text": "second"}}, false),
			toolResult("toolu_2", "plain", false),
			toolResult("toolu_3", []any{image}, false),
		}, nil),
	)
	got := getMessages(t, s, 10)
	if b, _ := json.Marshal(got); strings.Contains(string(b), marker) {
		t.Fatalf("base64 data is carried: %s", b)
	}
	want := []provider.Part{
		toolOf("Edit", "completed", `{"z": 1,  "a": [1, 2], "n": {"k": "v"}}`, "first\nsecond"),
		toolOf("Noop", "completed", "", "plain"),
		toolOf("Shot", "completed", "{}", ""),
		toolOf("Quiet", "pending", "{}", ""),
	}
	if len(got) != 1 || !reflect.DeepEqual(got[0].Parts, want) {
		gb, _ := json.Marshal(got)
		wb, _ := json.Marshal(want)
		t.Fatalf("parts = %s\nwant   %s", gb, wb)
	}
}

// Hand-built transcripts per Claude Code version family (placeholder text and
// ids only) map to the pinned golden messages. A new family adds a directory.
func TestMessagesGoldenFixturesPerVersion(t *testing.T) {
	dirs, err := filepath.Glob(filepath.Join("testdata", "messages", "tools-*"))
	if err != nil || len(dirs) < 2 {
		t.Fatalf("fixture families = %v, %v; want at least 2.1.310 and 2.1.312", dirs, err)
	}
	for _, dir := range dirs {
		name := filepath.Base(dir)
		t.Run(name, func(t *testing.T) {
			root := stageTestdata(t, "messages", name, t.TempDir())
			s, _ := scanFor(root)
			got := getMessages(t, s, 100)
			raw, err := os.ReadFile(filepath.Join(dir, "golden.json"))
			if err != nil {
				t.Fatal(err)
			}
			var want []provider.Message
			if err := json.Unmarshal(raw, &want); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) {
				gb, _ := json.MarshalIndent(got, "", "  ")
				t.Fatalf("messages = %s\nwant golden %s", gb, raw)
			}
		})
	}
}
