package commands

import (
	"cmp"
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

var (
	// ErrUnknownPermission is returned (wrapped; use errors.Is) by Approve for a
	// permission id absent from the log, without touching the provider.
	ErrUnknownPermission = errors.New("commands: unknown permission")
	// ErrProvider wraps a failed provider SendPrompt or Abort (a node.error was recorded).
	ErrProvider = errors.New("commands: provider call failed")
)

// Service is safe for concurrent use: mu makes every Ingest, Approve, Prompt and
// Abort (including their provider calls) mutually exclusive, so events that arrive
// while a command is DISPATCHED wait and are applied after Approve finishes.
// Ingest never calls the provider, so this cannot deadlock.
type Service struct {
	// ProviderTimeout bounds each provider call made under mu; zero means 30s. Its clock
	// starts once mu is held, so waiting for the lock never eats it, and it covers only
	// the call: the bookkeeping after a failure runs on the caller's ctx, not on the
	// expired budget.
	ProviderTimeout time.Duration

	mu    sync.Mutex
	store *events.Store
	prov  provider.Provider
	clock func() time.Time

	// injectFault runs inside Ingest between the provider-event append and the
	// transition appends, so the atomicity tests can fail an ingest there. It is nil
	// in production, so its cost is one nil check per event.
	injectFault func() error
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

// Ingest records a provider event and advances the session's open command. The
// provider event and every command.transitioned row it causes are written in one
// transaction, so the log gains either all of them or none and exactly one Changed
// waiter wakes per event.
func (s *Service) Ingest(ctx context.Context, ev provider.Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := struct {
		SessionID    string          `json:"session_id"`
		PermissionID string          `json:"permission_id,omitempty"`
		Raw          json.RawMessage `json:"raw,omitempty"`
	}{ev.SessionID, ev.PermissionID, ev.Raw}
	if ev.Type == provider.PermissionAsked { // a request moves no command
		return s.append(ctx, nil, "provider."+ev.Type, ev.SessionID, "", p)
	}
	// The open command is resolved before the transaction opens: the store holds one
	// connection, so a Store read inside it would deadlock.
	c, ok, err := s.openCmd(ctx, ev.SessionID)
	if err != nil {
		return err
	}
	if !ok { // no command to keep atomic with
		return s.append(ctx, nil, "provider."+ev.Type, ev.SessionID, "", p)
	}
	tx, err := s.store.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := s.append(ctx, tx, "provider."+ev.Type, ev.SessionID, "", p); err != nil {
		return err
	}
	if s.injectFault != nil {
		if err := s.injectFault(); err != nil {
			return err
		}
	}
	if err := s.advance(ctx, tx, c, ev); err != nil {
		return err
	}
	return s.store.Commit(tx)
}

// advance writes the transitions ev causes for c; it writes nothing when ev moves no
// command. It runs inside Ingest's transaction, so its rows are never visible alone.
func (s *Service) advance(ctx context.Context, tx *sql.Tx, c *cmd, ev provider.Event) error {
	if ev.Type == provider.SessionError {
		var e struct {
			Error struct{ Data struct{ Message string } }
		}
		json.Unmarshal(ev.Raw, &e) // a malformed Raw just yields the fallback message
		return s.step(ctx, tx, c, Failed, fail("provider_error", e.Error.Data.Message))
	}
	var st struct{ Status struct{ Type string } }
	json.Unmarshal(ev.Raw, &st)
	switch {
	case ev.Type == provider.PermissionReplied && ev.PermissionID == c.PermissionID && c.State == Acknowledged,
		st.Status.Type == "busy" && c.State == Acknowledged:
		return s.step(ctx, tx, c, Executing, nil)
	case st.Status.Type == "idle" && (c.State == Acknowledged || c.State == Executing):
		// idle can beat the replied event: step through EXECUTING to keep the edges legal
		if c.State == Acknowledged {
			if err := s.step(ctx, tx, c, Executing, nil); err != nil {
				return err
			}
		}
		return s.step(ctx, tx, c, Succeeded, nil)
	}
	return nil // foreign replied, repeated idle, retry
}

// openCmd loads the session's newest non-terminal command with its latest state (mu held).
func (s *Service) openCmd(ctx context.Context, session string) (*cmd, bool, error) {
	id, ok, err := s.store.OpenCommandForSession(ctx, session)
	if !ok || err != nil {
		return nil, false, err
	}
	last, _, err := s.store.Latest(ctx, id)
	if err != nil {
		return nil, false, err
	}
	c := &cmd{session: session}
	if err := json.Unmarshal(last.Payload, &c.payload); err != nil {
		return nil, false, err
	}
	return c, true, nil
}

// nodeEvent appends a node.* event of the session.
func (s *Service) nodeEvent(ctx context.Context, typ, session string, p map[string]string) error {
	p["session_id"] = session
	return s.append(ctx, nil, typ, session, "", p)
}

// callProvider runs f on ctx bounded by ProviderTimeout (mu held).
func (s *Service) callProvider(ctx context.Context, f func(context.Context) error) error {
	c, cancel := context.WithTimeout(ctx, cmp.Or(s.ProviderTimeout, 30*time.Second))
	defer cancel()
	return f(c)
}

// providerFailed records a failed provider call as node.error and returns it as ErrProvider.
func (s *Service) providerFailed(ctx context.Context, op, session string, cause error) error {
	if err := s.nodeEvent(ctx, "node.error", session, map[string]string{"op": op, "message": cause.Error()}); err != nil {
		return err
	}
	return fmt.Errorf("%w: %w", ErrProvider, cause)
}

// Prompt records the prompt text verbatim as node.prompt, then sends it to the
// provider; provider events that follow therefore come after node.prompt. mu is held
// across SendPrompt. No command is created. A provider failure is recorded as
// node.error and returned as ErrProvider.
func (s *Service) Prompt(ctx context.Context, sessionID, text string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.nodeEvent(ctx, "node.prompt", sessionID, map[string]string{"text": text}); err != nil {
		return err
	}
	if err := s.callProvider(ctx, func(c context.Context) error { return s.prov.SendPrompt(c, sessionID, text) }); err != nil {
		return s.providerFailed(ctx, "prompt", sessionID, err)
	}
	return nil
}

// Abort cancels the session's open command (reason "aborted") if any, records
// node.abort, then calls the provider abort, all under mu. The events the provider
// emits afterwards arrive through Ingest and change no command. A provider failure
// is recorded as node.error and returned as ErrProvider.
func (s *Service) Abort(ctx context.Context, sessionID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok, err := s.openCmd(ctx, sessionID)
	if err != nil {
		return err
	}
	if ok {
		if err := s.step(ctx, nil, c, Cancelled, func(p *payload) { p.Reason = "aborted" }); err != nil {
			return err
		}
	}
	if err := s.nodeEvent(ctx, "node.abort", sessionID, map[string]string{}); err != nil {
		return err
	}
	if err := s.callProvider(ctx, func(c context.Context) error { return s.prov.Abort(c, sessionID) }); err != nil {
		return s.providerFailed(ctx, "abort", sessionID, err)
	}
	return nil
}

// Approve runs a reply_permission command for permissionID and returns its id.
// A provider ErrAlreadyResolved ends it REJECTED already_resolved, any other provider
// failure ends it FAILED; only infrastructure errors are returned.
func (s *Service) Approve(ctx context.Context, permissionID string, r provider.Reply) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	asked, ok, err := s.store.FindByPermission(ctx, "provider.permission.asked", permissionID)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", fmt.Errorf("%w: %q", ErrUnknownPermission, permissionID)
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
	if err := s.store.Commit(tx); err != nil {
		return "", err
	}
	if to == Rejected {
		return c.CommandID, nil
	}
	if err := s.callProvider(ctx, func(cc context.Context) error { return s.prov.ReplyPermission(cc, c.session, permissionID, r) }); err != nil {
		if errors.Is(err, provider.ErrAlreadyResolved) {
			return c.CommandID, s.step(ctx, nil, c, Rejected, func(p *payload) { p.Reason = "already_resolved" })
		}
		return c.CommandID, s.step(ctx, nil, c, Failed, fail("provider_error", err.Error()))
	}
	return c.CommandID, s.step(ctx, nil, c, Acknowledged, nil)
}
