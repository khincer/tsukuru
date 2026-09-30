// Package provider defines the agent-backend contract (fake now, OpenCode later).
package provider

import (
	"context"
	"encoding/json"
	"errors"
)

// Event types mirror OpenCode 1.18.33 SSE event names.
const (
	PermissionAsked   = "permission.asked"
	PermissionReplied = "permission.replied"
	SessionStatus     = "session.status" // Raw: {"status":{"type":"busy|idle|retry"}}
	SessionError      = "session.error"  // Raw: {"error":{"name":..,"data":{"message":..}}}
)

// Event is a normalized provider event. PermissionID is the asked id / replied requestID.
type Event struct {
	Type, SessionID, PermissionID string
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

// Session is a provider session as listed to the API. Updated is the provider's
// last-update timestamp (OpenCode: time.updated, unit unverified).
type Session struct {
	ID        string `json:"id"`
	ProjectID string `json:"project_id"`
	Directory string `json:"directory"`
	Title     string `json:"title"`
	Updated   int64  `json:"updated"`
}

type Provider interface {
	// Connect is called once. It returns only when the provider is ready to
	// deliver events, and the returned channel is closed when ctx is done.
	// Reconnection after a transport loss is the provider's concern, not the caller's.
	Connect(ctx context.Context) (<-chan Event, error)
	ReplyPermission(ctx context.Context, sessionID, permissionID string, r Reply) error
	SendPrompt(ctx context.Context, sessionID, text string) error
	Abort(ctx context.Context, sessionID string) error
	// Sessions lists the provider's sessions (P0: one project, no scoping).
	Sessions(ctx context.Context) ([]Session, error)
}
