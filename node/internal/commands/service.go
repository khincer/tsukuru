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
	"slices"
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
//
// The cost is latency, accepted on purpose: while one call holds mu, the event stream
// and every other POST wait. Each provider REST request is bounded at 10s by the
// adapter's HTTP client and each call under mu by ProviderTimeout (30s), so Prompt and
// Approve hold it up to ~10s and Abort, which makes 2+N requests, up to ~30s. Approve
// must hold it across ReplyPermission (replied and idle can arrive before ACKNOWLEDGED
// is written); Abort keeps it so a Prompt queued behind it cannot reach the provider
// first. Narrowing Abort's hold is possible but changes that ordering.
type Service struct {
	// ProviderTimeout bounds each provider call made under mu; zero means 30s. Its clock
	// starts once mu is held, so waiting for the lock never eats it, and it covers only
	// the call: the bookkeeping after a failure runs on the caller's ctx, not on the
	// expired budget.
	ProviderTimeout time.Duration

	// RecoveryTimeout bounds the provider truth queries RunRecovery makes; zero means
	// 10s. They run under mu too, so the budget starts once the lock is held.
	RecoveryTimeout time.Duration

	mu    sync.Mutex
	store *events.Store
	prov  provider.Provider
	clock func() time.Time

	// injectFault runs at the top of advance (once per command), and in Abort after the
	// cancellations and before node.abort, so the atomicity tests can fail an ingest,
	// a recovery or an abort before anything commits. It is nil in production, so its
	// cost is one nil check per event.
	injectFault func() error

	// afterRecoveryCommit runs right after one stranded command's transaction commits
	// and before the next command is recovered, so a test can stop a run at that exact
	// boundary. It is nil in production, so its cost is one nil check per recovered
	// command.
	afterRecoveryCommit func()
}

func New(s *events.Store, p provider.Provider, clock func() time.Time) *Service {
	return &Service{store: s, prov: p, clock: clock}
}

// setAfterRecoveryCommit installs the per-command recovery hook. It is unexported and
// never called in production. cmd/tsukuru's test drives it with go:linkname, because a
// _test.go file here is not part of what an importer links against and so cannot carry
// the hook to that package.
func setAfterRecoveryCommit(s *Service, f func()) { s.afterRecoveryCommit = f }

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

// Ingest records a provider event and advances every open command of the session. The
// provider event and every command.transitioned row it causes, for all of those
// commands, are written in one transaction, so the log gains either all of them or none
// and exactly one Changed waiter wakes per event.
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
	// The open commands are resolved before the transaction opens: the store holds one
	// connection, so a Store read inside it would deadlock.
	cs, err := s.openCmds(ctx, ev.SessionID)
	if err != nil {
		return err
	}
	if len(cs) == 0 { // no command to keep atomic with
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
	for _, c := range cs {
		if err := s.advance(ctx, tx, c, ev); err != nil {
			return err
		}
	}
	return s.store.Commit(tx)
}

// advance writes the transitions ev causes for c; it writes nothing when ev moves no
// command. It runs inside Ingest's or recovery's transaction, so its rows are never
// visible alone.
func (s *Service) advance(ctx context.Context, tx *sql.Tx, c *cmd, ev provider.Event) error {
	if s.injectFault != nil {
		if err := s.injectFault(); err != nil {
			return err
		}
	}
	if ev.Type == provider.SessionError {
		// A command with no edge to FAILED (REQUESTED, ACCEPTED) is skipped, not an error:
		// one such command must not roll back the whole Ingest or stop Run. The other
		// events need no such guard, they only act on ACKNOWLEDGED/EXECUTING.
		if !Can(c.State, Failed) {
			return nil
		}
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

// openCmds loads every non-terminal command of the session with its latest state, in
// the order of their newest rows (mu held; never inside a transaction).
func (s *Service) openCmds(ctx context.Context, session string) ([]*cmd, error) {
	rows, err := s.store.OpenCommands(ctx, session)
	if err != nil {
		return nil, err
	}
	cs := make([]*cmd, len(rows))
	for i, r := range rows {
		cs[i] = &cmd{session: session}
		if err := json.Unmarshal(r.Payload, &cs[i].payload); err != nil {
			return nil, err
		}
	}
	return cs, nil
}

// nodeEvent appends a node.* event of the session.
func (s *Service) nodeEvent(ctx context.Context, typ, session string, p map[string]string) error {
	p["session_id"] = session
	return s.append(ctx, nil, typ, session, "", p)
}

// RunRecovery reconciles every command stranded at DISPATCHED against provider truth
// and must finish before the HTTP server answers, so no client sees an unrecovered log.
// Truth is the provider's, never elapsed local time: SSE has no replay. A truth query
// that fails or times out returns its error and writes nothing, so the caller can log
// it and serve anyway; the next start retries. Every command is committed on its own,
// so an interrupted run leaves the remainder to the next start.
//
// mu is held for the whole run on purpose: an event that lands mid-recovery would
// otherwise advance a command this loop is deciding on. That blocks the stream for the
// length of one truth query, bounded by RecoveryTimeout.
func (s *Service) RunRecovery(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	stranded, err := s.store.DispatchedCommands(ctx)
	if err != nil || len(stranded) == 0 {
		return err
	}
	// Both reads are resolved before any transaction opens: the store holds one
	// connection, so a Store read inside one would deadlock. The two queries answer for
	// the whole world at once, which is why they are made once and not per command.
	tctx, cancel := context.WithTimeout(ctx, cmp.Or(s.RecoveryTimeout, 10*time.Second))
	defer cancel()
	unresolved, err := s.prov.UnresolvedPermissions(tctx)
	if err != nil {
		return err
	}
	status, err := s.prov.SessionStatusMap(tctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, ev := range stranded {
		if err := s.recover(ctx, ev, unresolved, status); err != nil {
			errs = append(errs, err) // one bad command must not strand the rest
		}
	}
	return errors.Join(errs...)
}

// recover commits one stranded command on its own. Everything it needs is in ev (the
// newest DISPATCHED row, so no Store read is needed and none may be made once its
// transaction opens) and in the truth already queried under mu.
func (s *Service) recover(ctx context.Context, ev events.Event, unresolved []string, status map[string]string) error {
	var p payload
	if err := json.Unmarshal(ev.Payload, &p); err != nil {
		return err
	}
	c := &cmd{p, ev.SessionID}
	tx, err := s.store.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	switch {
	case slices.Contains(unresolved, p.PermissionID):
		// The reply never landed. Sending it now would race a human answering the same
		// question, so record the interruption and leave the permission approvable.
		if err := s.step(ctx, tx, c, Failed, fail("recovery_interrupted",
			"the reply never reached the provider; approve again to retry")); err != nil {
			return err
		}
	case status[ev.SessionID] == "busy":
		// Still working: bridge to ACKNOWLEDGED and write no terminal state, because the
		// live stream completes the command from the next status event.
		if err := s.step(ctx, tx, c, Acknowledged, nil); err != nil {
			return err
		}
	default: // idle, or absent from the status map, which counts as idle
		if err := s.step(ctx, tx, c, Acknowledged, nil); err != nil {
			return err
		}
		// advance steps through EXECUTING because the replied event never arrived here,
		// and DISPATCHED cannot reach SUCCEEDED directly.
		if err := s.advance(ctx, tx, c, provider.Event{Type: provider.SessionStatus,
			SessionID: ev.SessionID, Raw: []byte(`{"status":{"type":"idle"}}`)}); err != nil {
			return err
		}
	}
	if err := s.store.Commit(tx); err != nil {
		return err
	}
	if s.afterRecoveryCommit != nil {
		s.afterRecoveryCommit() // after the commit, so this command's rows are already durable
	}
	return nil
}

// resolved reports whether the log alone already settles permissionID: a recorded
// reply, a live command, or a SUCCEEDED one. FAILED, CANCELLED and REJECTED settle
// nothing, which is what makes a retry after them possible.
//
// It runs before Approve's transaction opens, because the store holds one connection
// and a read inside an open transaction would deadlock. mu is what makes the
// check-then-write atomic instead: every writer (Ingest, Approve, Prompt, Abort,
// RunRecovery) holds it, so nothing can change the log between the two.
func (s *Service) resolved(ctx context.Context, permissionID string) (bool, error) {
	if _, ok, err := s.store.FindByPermission(ctx, "provider.permission.replied", permissionID); ok || err != nil {
		return ok, err
	}
	if _, ok, err := s.store.FindNonTerminalCommand(ctx, permissionID); ok || err != nil {
		return ok, err
	}
	latest, ok, err := s.store.FindByPermission(ctx, transitioned, permissionID)
	if err != nil || !ok {
		return false, err
	}
	var p payload
	if err := json.Unmarshal(latest.Payload, &p); err != nil {
		return false, err
	}
	return p.State == Succeeded, nil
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

// Abort cancels every open command of the session (reason "aborted") and records
// node.abort in one transaction, then calls the provider abort, all under mu. The
// provider call stays outside the transaction so no tx is held open across provider
// HTTP. The events the provider emits afterwards arrive through Ingest and change no
// command. A provider failure is recorded as node.error and returned as ErrProvider.
func (s *Service) Abort(ctx context.Context, sessionID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Resolved before the transaction opens: the store holds one connection, so a Store
	// read inside it would deadlock.
	cs, err := s.openCmds(ctx, sessionID)
	if err != nil {
		return err
	}
	tx, err := s.store.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, c := range cs {
		if err := s.step(ctx, tx, c, Cancelled, func(p *payload) { p.Reason = "aborted" }); err != nil {
			return err
		}
	}
	if s.injectFault != nil {
		if err := s.injectFault(); err != nil {
			return err
		}
	}
	if err := s.append(ctx, tx, "node.abort", sessionID, "", map[string]string{"session_id": sessionID}); err != nil {
		return err
	}
	if err := s.store.Commit(tx); err != nil {
		return err
	}
	if err := s.callProvider(ctx, func(c context.Context) error { return s.prov.Abort(c, sessionID) }); err != nil {
		return s.providerFailed(ctx, "abort", sessionID, err)
	}
	return nil
}

// Approve runs a reply_permission command for permissionID and returns its id.
// A permission the log already settles, or that a command for it is still holding, is
// REJECTED already_resolved without reaching the provider. A provider
// ErrAlreadyResolved ends it REJECTED already_resolved, any other provider failure
// ends it FAILED; only infrastructure errors are returned.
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
	// The uniqueness check: a second approval of a live permission must lose, and only
	// mu plus this read make that certain.
	resolved, err := s.resolved(ctx, permissionID)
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
	if resolved {
		if err := s.step(ctx, tx, c, Rejected, func(p *payload) { p.Reason = "already_resolved" }); err != nil {
			return "", err
		}
	} else {
		if err := s.step(ctx, tx, c, Accepted, nil); err != nil {
			return "", err
		}
		if err := s.step(ctx, tx, c, Dispatched, nil); err != nil {
			return "", err
		}
	}
	if err := s.store.Commit(tx); err != nil {
		return "", err
	}
	if resolved {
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
