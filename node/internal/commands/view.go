package commands

import (
	"encoding/json"
	"errors"
	"fmt"

	"tsukuru/node/internal/events"
	"tsukuru/node/internal/provider"
)

// View is one command as read from its rows (CommandView in protocol/openapi.yaml). Nothing
// of it is stored: ViewOf derives it, and the stored payloads stay as written.
type View struct {
	CommandID    string         `json:"command_id"`
	Kind         string         `json:"kind"`
	SessionID    string         `json:"session_id"`
	PermissionID string         `json:"permission_id"`
	Reply        provider.Reply `json:"reply,omitempty"`
	State        State          `json:"state"`
	Reason       string         `json:"reason,omitempty"`
	CreatedAt    string         `json:"created_at"`
	UpdatedAt    string         `json:"updated_at"`
	CompletedAt  string         `json:"completed_at,omitempty"` // only once the state is terminal
	Error        *ViewError     `json:"error,omitempty"`        // only when the state is FAILED
}

// ViewError is the error_code and error_message of a FAILED command.
type ViewError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// ViewOf derives the view of a command from its transition rows, ascending by seq. Every
// step copies the whole payload, so the newest row carries the current state; created_at is
// the first row's ts (REQUESTED) and updated_at the newest row's. It reads only the rows
// passed in. No rows is an error.
func ViewOf(rows []events.Event) (View, error) {
	if len(rows) == 0 {
		return View{}, errors.New("commands: view of a command with no rows")
	}
	last := rows[len(rows)-1]
	var p payload
	if err := json.Unmarshal(last.Payload, &p); err != nil {
		return View{}, fmt.Errorf("commands: payload of row %d: %w", last.Seq, err)
	}
	v := View{CommandID: p.CommandID, Kind: p.Kind, SessionID: last.SessionID, PermissionID: p.PermissionID,
		Reply: p.Reply, State: p.State, Reason: p.Reason, CreatedAt: rows[0].TS, UpdatedAt: last.TS}
	if _, open := edges[p.State]; !open {
		v.CompletedAt = last.TS
	}
	if p.State == Failed {
		v.Error = &ViewError{Code: p.ErrorCode, Message: p.ErrorMessage}
	}
	return v, nil
}
