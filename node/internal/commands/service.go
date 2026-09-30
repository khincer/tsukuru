package commands

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"tsukuru/node/internal/events"
	"tsukuru/node/internal/provider"
)

const (
	kind         = "reply_permission"
	transitioned = "command.transitioned"
)

type Service struct {
	store *events.Store
	prov  provider.Provider
	clock func() time.Time
}

func New(s *events.Store, p provider.Provider, clock func() time.Time) *Service {
	return &Service{s, p, clock}
}

// payload is CommandTransitionedPayload in protocol/openapi.yaml.
type payload struct {
	CommandID    string         `json:"command_id"`
	Kind         string         `json:"kind"`
	State        State          `json:"state"`
	PermissionID string         `json:"permission_id"`
	Reply        provider.Reply `json:"reply,omitempty"`
	Reason       string         `json:"reason,omitempty"`
	ErrorCode    string         `json:"error_code,omitempty"`
	ErrorMessage string         `json:"error_message,omitempty"`
}

// cmd is a command's identity plus its current state.
type cmd struct {
	payload
	session string
}

func (s *Service) append(ctx context.Context, tx *sql.Tx, typ, session, corr string, p any) error {
	b, err := json.Marshal(p)
	if err != nil {
		return err
	}
	_, err = s.store.Append(ctx, tx, events.Event{TS: s.clock().UTC().Format(time.RFC3339Nano),
		Type: typ, SessionID: session, CorrelationID: corr, Payload: b})
	return err
}

// step moves c to `to`, refusing illegal transitions without writing anything.
func (s *Service) step(ctx context.Context, tx *sql.Tx, c *cmd, to State, mod func(*payload)) error {
	if c.State != "" && !Can(c.State, to) {
		return fmt.Errorf("illegal transition %s -> %s", c.State, to)
	}
	p := c.payload
	p.State = to
	if mod != nil {
		mod(&p)
	}
	if err := s.append(ctx, tx, transitioned, c.session, c.CommandID, p); err != nil {
		return err
	}
	c.payload = p
	return nil
}

func fail(code, msg string) func(*payload) {
	if msg == "" {
		msg = code
	}
	return func(p *payload) { p.ErrorCode, p.ErrorMessage = code, msg }
}

// Ingest records a provider event and advances the session's open command.
func (s *Service) Ingest(ctx context.Context, ev provider.Event) error {
	p := struct {
		SessionID    string          `json:"session_id"`
		PermissionID string          `json:"permission_id,omitempty"`
		Raw          json.RawMessage `json:"raw,omitempty"`
	}{ev.SessionID, ev.PermissionID, ev.Raw}
	if err := s.append(ctx, nil, "provider."+ev.Type, ev.SessionID, "", p); err != nil {
		return err
	}
	if ev.Type != provider.SessionStatus && ev.Type != provider.SessionError {
		return nil
	}
	id, ok, err := s.store.OpenCommandForSession(ctx, ev.SessionID)
	if !ok || err != nil {
		return err
	}
	last, _, err := s.store.Latest(ctx, id)
	if err != nil {
		return err
	}
	c := cmd{session: ev.SessionID}
	if err := json.Unmarshal(last.Payload, &c.payload); err != nil {
		return err
	}
	if ev.Type == provider.SessionError {
		var e struct {
			Error struct{ Data struct{ Message string } }
		}
		json.Unmarshal(ev.Raw, &e) // a malformed Raw just yields the fallback message
		return s.step(ctx, nil, &c, Failed, fail("provider_error", e.Error.Data.Message))
	}
	var st struct{ Status struct{ Type string } }
	json.Unmarshal(ev.Raw, &st)
	switch {
	case st.Status.Type == "busy" && c.State == Acknowledged:
		return s.step(ctx, nil, &c, Executing, nil)
	case st.Status.Type == "idle" && c.State == Executing:
		return s.step(ctx, nil, &c, Succeeded, nil)
	}
	return nil // e.g. repeated idle, retry
}

// Approve runs a reply_permission command for permissionID and returns its id.
// Provider failures end the command FAILED; only infrastructure errors are returned.
func (s *Service) Approve(ctx context.Context, permissionID string, r provider.Reply) (string, error) {
	asked, ok, err := s.store.FindByPermission(ctx, "provider.permission.asked", permissionID)
	if err != nil || !ok {
		return "", fmt.Errorf("unknown permission %q: %v", permissionID, err)
	}
	_, resolved, err := s.store.FindByPermission(ctx, "provider.permission.replied", permissionID)
	if err != nil {
		return "", err
	}
	var b [8]byte
	rand.Read(b[:])
	c := &cmd{payload{CommandID: "cmd-" + hex.EncodeToString(b[:]), Kind: kind, PermissionID: permissionID, Reply: r}, asked.SessionID}

	tx, err := s.store.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	if err := s.step(ctx, tx, c, Requested, nil); err != nil {
		return "", err
	}
	to := Accepted
	if !resolved {
		err = s.step(ctx, tx, c, Accepted, nil) // unique index decides the race
		if err != nil && !strings.Contains(err.Error(), "UNIQUE") {
			return "", err
		}
		resolved = err != nil
	}
	if resolved {
		to = Rejected
		if err := s.step(ctx, tx, c, Rejected, func(p *payload) { p.Reason = "already_resolved" }); err != nil {
			return "", err
		}
	} else if err := s.step(ctx, tx, c, Dispatched, nil); err != nil {
		return "", err
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	if to == Rejected {
		return c.CommandID, nil
	}
	if err := s.prov.ReplyPermission(ctx, c.session, permissionID, r); err != nil {
		return c.CommandID, s.step(ctx, nil, c, Failed, fail("provider_error", err.Error()))
	}
	return c.CommandID, s.step(ctx, nil, c, Acknowledged, nil)
}
