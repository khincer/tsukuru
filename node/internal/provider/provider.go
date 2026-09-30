// Package provider defines the agent-backend contract (fake now, OpenCode later).
package provider

import (
	"context"
	"encoding/json"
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

type Provider interface {
	Connect(ctx context.Context) (<-chan Event, error)
	ReplyPermission(ctx context.Context, sessionID, permissionID string, r Reply) error
	SendPrompt(ctx context.Context, sessionID, text string) error
	Abort(ctx context.Context, sessionID string) error
}
