// Package claude drives Claude Code (`claude -p` stream-json) for Tsukuru.
//
// wire.go holds the protocol types and decode.go the line reader. They
// are the only files that know the JSON shape of the child's stdout, so
// a protocol change touches these two files.
package claude

import "encoding/json"

// Kind classifies a decoded stdout message. Types the adapter does not
// know are never returned by the decoder (they are counted and ignored).
type Kind int

const (
	// KindUnknown is the zero value; the decoder never returns it.
	KindUnknown Kind = iota
	// KindSystemInit is system/init. It repeats on every turn of a live
	// child: it is a turn header, never a new process.
	KindSystemInit
	// KindSystem is any other system/<subtype> (hook_*, commands_changed,
	// informational, thinking_tokens, task_*). Decoded, never mapped.
	KindSystem
	KindAssistant
	// KindUser carries tool results.
	KindUser
	KindStreamEvent
	KindResult
	KindControlRequest
	KindControlResponse
	KindControlCancel
	// KindRateLimit is rate_limit_event. Decoded, never mapped.
	KindRateLimit
)

// Message is the envelope of one stdout line. Every field is optional on
// the wire; a field that is absent or has an unexpected type reads as its
// zero value and never costs the message.
type Message struct {
	Kind    Kind
	Type    string
	Subtype string

	SessionID string
	// RequestID is a string on the wire. For a control_response it falls
	// back to response.request_id when the top level has none.
	RequestID string

	Request  json.RawMessage
	Response json.RawMessage

	// IsError and TerminalReason decide the outcome of a result, not
	// Subtype alone: an API error is subtype "success" with is_error true.
	IsError        bool
	TerminalReason string
	StopReason     string
	NumTurns       int
	// Result is the model's final text. It is untrusted output and MUST
	// NOT reach an event, an error or a log line.
	Result string
	// ErrorCount is len(errors). The error texts are dropped on purpose:
	// they are never surfaced.
	ErrorCount int

	Capabilities      []string
	ClaudeCodeVersion string
}

// Failed reports whether a result ended in error: is_error is set, or
// the subtype is an error_* one. It is meaningless for other kinds.
func (m Message) Failed() bool {
	return m.IsError || len(m.Subtype) >= 5 && m.Subtype[:5] == "error"
}

// ControlSubtype returns request.subtype of a control_request, or "".
func (m Message) ControlSubtype() string {
	var r struct {
		Subtype json.RawMessage `json:"subtype"`
	}
	if len(m.Request) == 0 || json.Unmarshal(m.Request, &r) != nil {
		return ""
	}
	return asString(r.Subtype)
}

// CanUseTool is the request body of a can_use_tool control_request.
// There is no decision_reason on the wire (live check L3).
type CanUseTool struct {
	ToolName              string
	Input                 json.RawMessage
	ToolUseID             string
	BlockedPath           string
	Description           string
	DisplayName           string
	PermissionSuggestions json.RawMessage
}

// CanUseTool decodes the request of a can_use_tool control_request.
func (m Message) CanUseTool() (CanUseTool, bool) {
	if m.Kind != KindControlRequest || m.ControlSubtype() != "can_use_tool" {
		return CanUseTool{}, false
	}
	var r struct {
		ToolName              json.RawMessage `json:"tool_name"`
		Input                 json.RawMessage `json:"input"`
		ToolUseID             json.RawMessage `json:"tool_use_id"`
		BlockedPath           json.RawMessage `json:"blocked_path"`
		Description           json.RawMessage `json:"description"`
		DisplayName           json.RawMessage `json:"display_name"`
		PermissionSuggestions json.RawMessage `json:"permission_suggestions"`
	}
	if json.Unmarshal(m.Request, &r) != nil {
		return CanUseTool{}, false
	}
	return CanUseTool{
		ToolName:              asString(r.ToolName),
		Input:                 r.Input,
		ToolUseID:             asString(r.ToolUseID),
		BlockedPath:           asString(r.BlockedPath),
		Description:           asString(r.Description),
		DisplayName:           asString(r.DisplayName),
		PermissionSuggestions: r.PermissionSuggestions,
	}, true
}

// envelope is the on-the-wire shape. Every field is a RawMessage so that
// one mistyped field cannot fail the whole line.
type envelope struct {
	Type              json.RawMessage `json:"type"`
	Subtype           json.RawMessage `json:"subtype"`
	SessionID         json.RawMessage `json:"session_id"`
	RequestID         json.RawMessage `json:"request_id"`
	Request           json.RawMessage `json:"request"`
	Response          json.RawMessage `json:"response"`
	IsError           json.RawMessage `json:"is_error"`
	Result            json.RawMessage `json:"result"`
	StopReason        json.RawMessage `json:"stop_reason"`
	TerminalReason    json.RawMessage `json:"terminal_reason"`
	NumTurns          json.RawMessage `json:"num_turns"`
	Errors            json.RawMessage `json:"errors"`
	Capabilities      json.RawMessage `json:"capabilities"`
	ClaudeCodeVersion json.RawMessage `json:"claude_code_version"`
}
