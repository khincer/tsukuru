package commands

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"tsukuru/node/internal/events"
	"tsukuru/node/internal/provider"
)

const (
	kind         = "reply_permission"
	transitioned = "command.transitioned"
)

// Service is safe for concurrent use: mu makes every Ingest and every Approve
// (including its provider reply call) mutually exclusive, so events that arrive
// while a command is DISPATCHED wait and are applied after Approve finishes.
// Ingest never calls the provider, so this cannot deadlock.
type Service struct {
	mu    sync.Mutex
	store *events.Store
	prov  provider.Provider
	clock func() time.Time
}

func New(s *events.Store, p provider.Provider, clock func() time.Time) *Service {
	return &Service{store: s, prov: p, clock: clock}
}

// Run ingests events from ch in order. It returns nil when ch closes, ctx.Err()
// when ctx is done, or the first Ingest error.
func (s *Service) Run(ctx context.Context, ch <-chan provider.Event) error {
	for {
		select {
		case ev, ok := <-ch:
			if !ok {
				return nil
			}
			if err := s.Ingest(ctx, ev); err != nil {
				return err
			}
		case <-ctx.Done():
			return ctx.Err()
		}
	}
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
	s.mu.Lock()
	defer s.mu.Unlock()
	p := struct {
		SessionID    string          `json:"session_id"`
		PermissionID string          `json:"permission_id,omitempty"`
		Raw          json.RawMessage `json:"raw,omitempty"`
	}{ev.SessionID, ev.PermissionID, ev.Raw}
	if err := s.append(ctx, nil, "provider."+ev.Type, ev.SessionID, "", p); err != nil {
		return err
	}
	if ev.Type == provider.PermissionAsked {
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
	case ev.Type == provider.PermissionReplied && ev.PermissionID == c.PermissionID && c.State == Acknowledged,
		st.Status.Type == "busy" && c.State == Acknowledged:
		return s.step(ctx, nil, &c, Executing, nil)
	case st.Status.Type == "idle" && (c.State == Acknowledged || c.State == Executing):
		// idle can beat the replied event: step through EXECUTING to keep the edges legal
		if c.State == Acknowledged {
			if err := s.step(ctx, nil, &c, Executing, nil); err != nil {
				return err
			}
		}
		return s.step(ctx, nil, &c, Succeeded, nil)
	}
	return nil // foreign replied, repeated idle, retry
}

// Approve runs a reply_permission command for permissionID and returns its id.
// A provider ErrAlreadyResolved ends it REJECTED already_resolved, any other provider
// failure ends it FAILED; only infrastructure errors are returned.
func (s *Service) Approve(ctx context.Context, permissionID string, r provider.Reply) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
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
		if err != nil && !errors.Is(err, events.ErrUnique) {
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
		if errors.Is(err, provider.ErrAlreadyResolved) {
			return c.CommandID, s.step(ctx, nil, c, Rejected, func(p *payload) { p.Reason = "already_resolved" })
		}
		return c.CommandID, s.step(ctx, nil, c, Failed, fail("provider_error", err.Error()))
	}
	return c.CommandID, s.step(ctx, nil, c, Acknowledged, nil)
}
