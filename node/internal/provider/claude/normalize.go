package claude

import (
	"bytes"
	"encoding/json"
	"errors"
)

// maxInputBytes caps the tool input carried in a permission Raw. A raw input longer than this
// is omitted and flagged with input_truncated, so one huge Write cannot bloat the event log.
const maxInputBytes = 64 << 10

// errBadAsk is the only error normalizeAsk returns. It is fixed text: the request body may hold
// tool input, which must never reach an error.
var errBadAsk = errors.New("the Claude permission request could not be read")

// askRaw is the Raw of a permission.asked event for a Claude can_use_tool request: the
// normalized `action` and `resources` the web risk judge reads, then the native fields.
// A nil Action encodes as null (the tool cannot be named); everything else is omitted when absent.
type askRaw struct {
	Action         *string         `json:"action"`
	Resources      []string        `json:"resources,omitempty"`
	ToolName       string          `json:"tool_name,omitempty"`
	Input          json.RawMessage `json:"input,omitempty"`
	InputTrunc     bool            `json:"input_truncated,omitempty"`
	ToolUseID      string          `json:"tool_use_id,omitempty"`
	RequestID      string          `json:"request_id,omitempty"`
	BlockedPath    string          `json:"blocked_path,omitempty"`
	Description    string          `json:"description,omitempty"`
	DisplayName    string          `json:"display_name,omitempty"`
	Suggestions    json.RawMessage `json:"permission_suggestions,omitempty"`
	DecisionReason json.RawMessage `json:"decision_reason,omitempty"`
}

// normalizeAsk turns the `request` object of a can_use_tool control_request into the Raw of a
// permission.asked event. It is pure: no adapter state, no I/O. requestID is the native control
// request id ("" when the caller has none) and is kept alongside, never used as the permission id.
//
// action is the tool name. resources come from the tool's input, chosen by tool NAME: Bash the
// command, Read/Write/Edit/MultiEdit the file_path, NotebookEdit the notebook_path, Glob/Grep the
// path (when set) then the pattern, WebFetch the url, WebSearch the query. Any other tool, MCP
// ones included, has no resources: a command or path is never guessed from its input. Paths are
// copied verbatim (a Windows path keeps its backslashes) and the text is not HTML-escaped.
func normalizeAsk(requestID string, request json.RawMessage) (json.RawMessage, error) {
	var req map[string]json.RawMessage
	if err := json.Unmarshal(request, &req); err != nil || req == nil {
		return nil, errBadAsk
	}

	raw := askRaw{
		ToolName:    stringField(req, "tool_name"),
		RequestID:   requestID,
		ToolUseID:   stringField(req, "tool_use_id"),
		BlockedPath: stringField(req, "blocked_path"),
		Description: stringField(req, "description"),
		DisplayName: stringField(req, "display_name"),
	}
	if raw.ToolName != "" {
		raw.Action = &raw.ToolName
	}
	raw.Suggestions = present(req["permission_suggestions"])
	raw.DecisionReason = present(req["decision_reason"])

	if input := present(req["input"]); input != nil {
		if len(input) > maxInputBytes {
			raw.InputTrunc = true
		} else {
			raw.Input = input
		}
		raw.Resources = resourcesFor(raw.ToolName, input)
	}

	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(raw); err != nil {
		return nil, errBadAsk
	}
	return json.RawMessage(bytes.TrimRight(out.Bytes(), "\n")), nil
}

// resourcesFor names what a call touches, by tool name. Nil means unknown.
func resourcesFor(tool string, input json.RawMessage) []string {
	var in map[string]json.RawMessage
	if json.Unmarshal(input, &in) != nil {
		return nil
	}
	var keys []string
	switch tool {
	case "Bash":
		keys = []string{"command"}
	case "Read", "Write", "Edit", "MultiEdit":
		keys = []string{"file_path"}
	case "NotebookEdit":
		keys = []string{"notebook_path"}
	case "Glob", "Grep":
		keys = []string{"path", "pattern"}
	case "WebFetch":
		keys = []string{"url"}
	case "WebSearch":
		keys = []string{"query"}
	}
	var out []string
	for _, key := range keys {
		if s := stringField(in, key); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// stringField reads a string value and reads anything else (absent, null, a number) as "".
func stringField(m map[string]json.RawMessage, key string) string {
	var s string
	if json.Unmarshal(m[key], &s) != nil {
		return ""
	}
	return s
}

// present returns v, or nil when the key was absent or JSON null.
func present(v json.RawMessage) json.RawMessage {
	if len(v) == 0 || string(v) == "null" {
		return nil
	}
	return v
}
