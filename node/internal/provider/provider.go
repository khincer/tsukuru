// Package provider defines the agent-backend contract (fake now, OpenCode later).
package provider

import (
	"context"
	"encoding/json"
	"errors"
)

// Event types are the normalized provider event names (they happen to match the
// OpenCode SSE names the first adapter was written against).
//
// The Raw of every permission.asked event, and of a synthetic asked built from a
// resync, is a JSON object that carries `action` (string: the tool or operation name,
// null only when the provider cannot name it) and `resources` (array of strings, or a
// lone string taken as one resource: the command line, file path or URL the call
// touches; absent or empty when unknown). A provider may keep its native fields
// alongside. The web risk judge reads only `action` and `resources`, so it needs no
// per-provider code.
const (
	PermissionAsked   = "permission.asked"
	PermissionReplied = "permission.replied"
	SessionStatus     = "session.status" // Raw: {"status":{"type":"busy|idle|retry"}}
	SessionError      = "session.error"  // Raw: {"error":{"name":..,"data":{"message":..}}}
)

// Event is a normalized provider event. PermissionID is the asked id / replied requestID.
type Event struct {
	Type, SessionID, PermissionID string
	ProjectID                     string // set by the adapter; "" = unknown
	Provider                      string // member name, set by the Router, never by an adapter
	Raw                           json.RawMessage
}

// Reply is the permission answer: "once" or "reject" ("always" is out of scope).
type Reply string

const (
	Once   Reply = "once"
	Reject Reply = "reject"
)

// ErrAlreadyResolved is returned (wrapped; use errors.Is) by ReplyPermission
// when the permission was already resolved elsewhere.
var ErrAlreadyResolved = errors.New("provider: permission already resolved")

// ErrSessionNotFound is returned (wrapped; use errors.Is) by Messages when the
// provider does not know the session.
var ErrSessionNotFound = errors.New("provider: session not found")

// Message is one transcript entry. Role is user, assistant, system or other; Time is
// unix milliseconds.
type Message struct {
	ID    string `json:"id"`
	Role  string `json:"role"`
	Time  int64  `json:"time"`
	Parts []Part `json:"parts"`
}

// Part is one piece of a Message. Type is text, reasoning, tool or other; a provider
// type outside the first three is other and carries no payload. File URLs, metadata
// and base64 are never carried. Truncated is set by the API when it cut the part.
type Part struct {
	Type      string    `json:"type"`
	Text      string    `json:"text,omitempty"`
	Tool      *ToolCall `json:"tool,omitempty"`
	Truncated bool      `json:"truncated"`
}

// ToolCall is a tool part: Input and Output are text (Input is the raw JSON of the call).
type ToolCall struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Input  string `json:"input"`
	Output string `json:"output"`
}

// Session is a provider session as listed to the API. Updated is the provider's
// last-update timestamp (OpenCode: time.updated, unit unverified).
type Session struct {
	ID        string `json:"id"`
	ProjectID string `json:"project_id"`
	Directory string `json:"directory"`
	Title     string `json:"title"`
	Updated   int64  `json:"updated"`
	// Provider is the member name, set by the Router, never by an adapter.
	Provider string `json:"provider"`
}

// Usage is what a provider reports a session has consumed. A field the provider did not
// report is nil and absent from the JSON: a reported 0 is a value, and nothing is ever
// defaulted to 0. CostUSD is always the provider's own figure, never computed here.
type Usage struct {
	// Source is "session_total" (a provider-kept running total) or "message_sum" (the sum
	// of per-message figures).
	Source           string   `json:"source"`
	InputTokens      *int64   `json:"input_tokens,omitempty"`
	OutputTokens     *int64   `json:"output_tokens,omitempty"`
	ReasoningTokens  *int64   `json:"reasoning_tokens,omitempty"`
	CacheReadTokens  *int64   `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens *int64   `json:"cache_write_tokens,omitempty"`
	CostUSD          *float64 `json:"cost_usd,omitempty"`
	// Partial: the cost is a lower bound because the provider could not price every model.
	Partial bool `json:"partial"`
}

// Capabilities says what a provider can do. It is serializable (GET /node reports it)
// and needs no I/O to read. StartSession, AlwaysReply, PermissionsDurable and
// Transcripts are constant from construction: a wrong PermissionsDurable would select
// the destructive recovery rule. QueuedPrompts is final once Connect has returned (a
// version probe may set it); before that it holds the adapter's construction default.
type Capabilities struct {
	// StartSession: CreateSession can create a new session in a folder.
	StartSession bool `json:"start_session"`
	// AlwaysReply: a reply other than once|reject is accepted.
	AlwaysReply bool `json:"always_reply"`
	// PermissionsDurable: pending permissions survive a Node restart and are listed by
	// UnresolvedPermissions afterwards.
	PermissionsDurable bool `json:"permissions_durable"`
	// Transcripts: Messages returns real history.
	Transcripts bool `json:"transcripts"`
	// QueuedPrompts: a prompt sent to a busy session is queued rather than refused.
	QueuedPrompts bool `json:"queued_prompts"`
	// Usage: Usage returns provider-reported consumption. Like QueuedPrompts it is final
	// once Connect has returned.
	Usage bool `json:"usage"`
}

type Provider interface {
	// Capabilities reports what the provider supports. It performs no I/O.
	Capabilities() Capabilities

	// Connect is called once. It returns only when the provider is ready to
	// deliver events, and the returned channel is closed when ctx is done.
	// Reconnection after a transport loss is the provider's concern, not the caller's.
	Connect(ctx context.Context) (<-chan Event, error)
	ReplyPermission(ctx context.Context, sessionID, permissionID string, r Reply) error
	SendPrompt(ctx context.Context, sessionID, text string) error
	Abort(ctx context.Context, sessionID string) error

	// CreateSession creates a session working in dir and sends prompt as its first message.
	// A non-empty id with an error means the session exists but the prompt was not delivered.
	// Errors are fixed text: never the prompt, the folder or a provider body. A provider
	// without the StartSession capability returns errors.ErrUnsupported (wrapped).
	CreateSession(ctx context.Context, dir, prompt string) (sessionID string, err error)

	// Sessions lists the provider's sessions (P0: one project, no scoping).
	Sessions(ctx context.Context) ([]Session, error)

	// UnresolvedPermissions lists the permission ids still pending at the
	// provider, for startup recovery. A failing query returns an error; it never
	// guesses an answer, because "not in the list" would read as "resolved".
	UnresolvedPermissions(ctx context.Context) ([]string, error)

	// SessionStatusMap reports the known session statuses ("busy" or "idle").
	// Only sessions with a known status appear: a session absent from the map is
	// idle, and applying that rule is the caller's job, not this method's.
	// A failing query returns an error rather than a guessed status.
	SessionStatusMap(ctx context.Context) (map[string]string, error)

	// SessionErrors returns, for each queried session whose newest message is an
	// assistant message carrying an error, that raw error object. Sessions without
	// one are absent. A failing query returns an error; it never guesses, because
	// "not in the map" would read as "no failure".
	SessionErrors(ctx context.Context, sessionIDs []string) (map[string]json.RawMessage, error)

	// Messages returns the newest limit messages of a session, oldest first. An
	// unknown session returns ErrSessionNotFound (wrapped); a limit <= 0 returns an
	// empty slice, since clamping a caller's limit is the API's job. Content is
	// returned as the provider holds it: scrubbing and capping happen above.
	Messages(ctx context.Context, sessionID string, limit int) ([]Message, error)

	// Usage returns what the provider reports the session has consumed. An unknown
	// session returns ErrSessionNotFound (wrapped); a known session with nothing to
	// report returns nil, nil. A provider without the capability returns
	// errors.ErrUnsupported (wrapped).
	Usage(ctx context.Context, sessionID string) (*Usage, error)
}
