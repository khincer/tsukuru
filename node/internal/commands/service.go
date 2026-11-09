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
	// ErrIdempotencyConflict is returned by ApproveKeyed for a key already stored with different
	// parameters or by another kind of operation. It never names the key.
	ErrIdempotencyConflict = errors.New("commands: idempotency key reused for a different request")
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
	// OnApproval, when set, hears each live approval ask and resolve once its row is
	// committed. It runs with mu held, so it must return at once; it must be set before the
	// Service ingests anything and never changed after. It carries identifiers only.
	OnApproval func(ApprovalEvent)

	// ProviderTimeout bounds each provider call made under mu; zero means 30s. Its clock
	// starts once mu is held, so waiting for the lock never eats it, and it covers only
	// the call: the bookkeeping after a failure runs on the caller's ctx, not on the
	// expired budget.
	ProviderTimeout time.Duration

	// RecoveryTimeout bounds the provider truth queries RunRecovery makes; zero means
	// 10s. They run under mu too, so the budget starts once the lock is held.
	RecoveryTimeout time.Duration

	// Secrets are node-known values scrubbed from provider.permission.asked payloads
	// before they reach the append-only log. AddSecret may append while Ingest reads;
	// secretsMu guards the slice and never nests with mu except as mu -> secretsMu.
	Secrets []string

	secretsMu sync.RWMutex
	mu        sync.Mutex
	store     *events.Store
	prov      provider.Provider
	clock     func() time.Time

	// injectFault runs at the top of advance (once per command), and in Abort after all
	// its writes (node.abort and the cancellations) and before the commit, so the
	// atomicity tests can fail an ingest, a recovery or an abort before anything commits.
	// It is nil in production, so its cost is one nil check per event.
	injectFault func() error

	// afterRecoveryCommit runs right after one stranded command's transaction commits
	// and before the next command is recovered, so a test can stop a run at that exact
	// boundary. It is nil in production, so its cost is one nil check per recovered
	// command.
	afterRecoveryCommit func()

	// afterReconcileAppend runs right after one synthetic replied row commits and before the
	// next approval is expired, so a test can stop ReconcileApprovals at that exact boundary.
	// It is nil in production.
	afterReconcileAppend func()
}

// ApprovalEvent is what OnApproval hears: a permission asked (Asked) or resolved, by session
// and permission id. A resolve is a live replied, or a command that settled the permission
// (SUCCEEDED, or REJECTED because the provider already had it resolved). FAILED, CANCELLED
// and node.abort leave the card retryable (Store.Pending), so they resolve nothing. Replayed
// and reconciled state never reaches the hook.
type ApprovalEvent struct {
	Asked        bool
	SessionID    string
	PermissionID string
}

// notifyApproval calls OnApproval, if set. mu is held.
func (s *Service) notifyApproval(asked bool, session, permission string) {
	if s.OnApproval != nil && permission != "" {
		s.OnApproval(ApprovalEvent{Asked: asked, SessionID: session, PermissionID: permission})
	}
}

// notifySettled reports a permission a command settled without a replied row of its own. A
// permission whose replied row is already in the log was reported when that row was ingested,
// so it is not reported twice. mu is held; the Store read is outside any transaction.
func (s *Service) notifySettled(ctx context.Context, session, permission string) {
	if s.OnApproval == nil || permission == "" {
		return
	}
	if _, seen, err := s.store.FindByPermission(ctx, "provider.permission.replied", permission); err != nil || seen {
		return
	}
	s.notifyApproval(false, session, permission)
}

func New(s *events.Store, p provider.Provider, clock func() time.Time) *Service {
	return &Service{store: s, prov: p, clock: clock}
}

// AddSecret appends sec to Secrets. It never takes mu, so a pairing re-mint cannot
// stall behind a provider call Ingest is holding mu across.
func (s *Service) AddSecret(sec string) {
	s.secretsMu.Lock()
	defer s.secretsMu.Unlock()
	s.Secrets = append(s.Secrets, sec)
}

// setAfterRecoveryCommit installs the per-command recovery hook. It is unexported and
// never called in production. nodeapp's test drives it with go:linkname, because a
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
	// IdempotencyKey is set on an operation's first row only (step clears it before mod), and
	// omitted when empty: "" is a real value in ux_idem_key.
	IdempotencyKey string `json:"idempotency_key,omitempty"`
}

// cmd is a command's identity plus its current state. lastSeq is the seq of the row step
// last wrote for it, in memory only: Approve reads it to chain its own sequential rows.
type cmd struct {
	payload
	session string
	// project is the project_id of the command's own previous (or stranded, or asked) row, in
	// memory only. Every row step writes carries it; "" stores NULL.
	project string
	// provider is the member the command belongs to, in memory only: the provider of the row it
	// was loaded from, or the session's owner when it is created. Every row step writes carries
	// it; "" stores NULL.
	provider string
	lastSeq  int64
}

// Members is what a provider made of several members exposes; *provider.Router is one.
// When the Service's provider implements it, recovery and reconciliation run once per
// available member, and new rows carry the owning member's name.
type Members interface {
	Available() []string
	Member(name string) (provider.Provider, bool)
	Owner(sessionID string) (string, bool)
}

// ownerOf is the member owning session when the provider has members, "" otherwise or when
// no member owns it. It takes no Service lock of its own; the Router's lock is held only
// inside Owner, never across a call back into the Service.
func (s *Service) ownerOf(session string) string {
	if m, ok := s.prov.(Members); ok {
		o, _ := m.Owner(session)
		return o
	}
	return ""
}

// append writes one row and returns its seq, which is valid inside tx before it commits.
// prov is the provider the row belongs to and cause the seq of the row this one reacts to;
// "" and 0 store NULL.
func (s *Service) append(ctx context.Context, tx *sql.Tx, typ, prov, project, session, corr string, cause int64, p any) (int64, error) {
	b, err := json.Marshal(p)
	if err != nil {
		return 0, err
	}
	return s.store.Append(ctx, tx, events.Event{TS: s.clock().UTC().Format(time.RFC3339Nano), Type: typ,
		ProjectID: project, SessionID: session, CorrelationID: corr, CausationID: cause, Provider: prov, Payload: b})
}

// step moves c to `to` citing the row `cause`, refusing illegal transitions without
// writing anything. Only a successful write updates c (state and lastSeq). The idempotency key
// is cleared first, so a command loaded from the log (openCmds, recovery) never re-emits one.
func (s *Service) step(ctx context.Context, tx *sql.Tx, c *cmd, to State, cause int64, mod func(*payload)) error {
	if c.State != "" && !Can(c.State, to) {
		return fmt.Errorf("illegal transition %s -> %s", c.State, to)
	}
	p := c.payload
	p.IdempotencyKey = "" // cleared BEFORE mod: a row carries a key only if its own mod sets it
	p.State = to
	if mod != nil {
		mod(&p)
	}
	seq, err := s.append(ctx, tx, transitioned, c.provider, c.project, c.session, c.CommandID, cause, p)
	if err != nil {
		return err
	}
	c.payload, c.lastSeq = p, seq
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
		// ponytail: regex scrubbing cannot catch every secret shape in arbitrary
		// agent-authored shell text — the credential-in-log invariant is reduced, not closed.
		s.secretsMu.RLock()
		p.Raw = scrub(p.Raw, s.Secrets)
		s.secretsMu.RUnlock()
		if _, err := s.append(ctx, nil, "provider."+ev.Type, ev.Provider, ev.ProjectID, ev.SessionID, "", 0, p); err != nil {
			return err
		}
		s.notifyApproval(true, ev.SessionID, ev.PermissionID)
		return nil
	}
	// The open commands are resolved before the transaction opens: the store holds one
	// connection, so a Store read inside it would deadlock.
	cs, err := s.openCmds(ctx, ev.SessionID)
	if err != nil {
		return err
	}
	if len(cs) == 0 { // no command to keep atomic with
		if _, err := s.append(ctx, nil, "provider."+ev.Type, ev.Provider, ev.ProjectID, ev.SessionID, "", 0, p); err != nil {
			return err
		}
		s.notifyReplied(ev)
		return nil
	}
	tx, err := s.store.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	e, err := s.append(ctx, tx, "provider."+ev.Type, ev.Provider, ev.ProjectID, ev.SessionID, "", 0, p)
	if err != nil {
		return err
	}
	for _, c := range cs { // every row for this event, bridge rows included, cites its row e
		// A command whose rows predate provider tagging takes the provider of the event that
		// advances it: its session's provider is now known.
		c.provider = cmp.Or(c.provider, ev.Provider)
		if err := s.advance(ctx, tx, c, ev, e); err != nil {
			return err
		}
	}
	if err := s.store.Commit(tx); err != nil {
		return err
	}
	s.notifyReplied(ev)
	if ev.Type != provider.PermissionReplied { // a replied cannot succeed a command
		for _, c := range cs {
			if c.State == Succeeded {
				s.notifySettled(ctx, c.session, c.PermissionID)
			}
		}
	}
	return nil
}

// notifyReplied reports a live replied row as the permission's resolve. mu is held.
func (s *Service) notifyReplied(ev provider.Event) {
	if ev.Type == provider.PermissionReplied {
		s.notifyApproval(false, ev.SessionID, ev.PermissionID)
	}
}

// advance writes the transitions ev causes for c; it writes nothing when ev moves no
// command. It runs inside Ingest's or recovery's transaction, so its rows are never
// visible alone. Every row it writes, the bridge rows included, cites cause: the one row
// the trigger left in the log (the stored provider event, or the stranded DISPATCHED row).
func (s *Service) advance(ctx context.Context, tx *sql.Tx, c *cmd, ev provider.Event, cause int64) error {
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
		return s.step(ctx, tx, c, Failed, cause, fail("provider_error", e.Error.Data.Message))
	}
	var st struct{ Status struct{ Type string } }
	json.Unmarshal(ev.Raw, &st)
	switch {
	case ev.Type == provider.PermissionReplied && ev.PermissionID == c.PermissionID && c.State == Acknowledged,
		st.Status.Type == "busy" && c.State == Acknowledged:
		return s.step(ctx, tx, c, Executing, cause, nil)
	case st.Status.Type == "idle" && (c.State == Acknowledged || c.State == Executing):
		// idle can beat the replied event: step through EXECUTING to keep the edges legal
		if c.State == Acknowledged {
			if err := s.step(ctx, tx, c, Executing, cause, nil); err != nil {
				return err
			}
		}
		return s.step(ctx, tx, c, Succeeded, cause, nil)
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
		cs[i] = &cmd{session: session, project: r.ProjectID, provider: r.Provider}
		if err := json.Unmarshal(r.Payload, &cs[i].payload); err != nil {
			return nil, err
		}
	}
	return cs, nil
}

// newID returns prefix and 16 lowercase hex characters (8 crypto-random bytes): "cmd-" names a
// command, "op-" a Prompt or Abort call.
func newID(prefix string) string {
	var b [8]byte
	rand.Read(b[:])
	return prefix + hex.EncodeToString(b[:])
}

// nodeEvent appends a node.* event of the session under the operation id op, citing the row
// cause (0 stores NULL), and returns its seq. The row carries the session's owner (ownerOf).
func (s *Service) nodeEvent(ctx context.Context, typ, project, session, op string, cause int64, p map[string]string) (int64, error) {
	p["session_id"] = session
	return s.append(ctx, nil, typ, s.ownerOf(session), project, session, op, cause, p)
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
//
// When the provider has members (Members), recovery runs once per available member, by that
// member's own durability and against its own truth, over only the rows it owns (owns). A
// member that is down, and a row no member owns, are left untouched and are no error:
// RecoverMember recovers that member once it is back. A member's failure never stops the
// others; the errors are joined.
func (s *Service) RunRecovery(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ok := s.prov.(Members)
	if !ok {
		return s.recoverWith(ctx, s.prov, "", nil)
	}
	var errs []error
	for _, name := range m.Available() {
		if err := s.forMember(ctx, m, name, s.recoverWith); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// RecoverMember runs recovery, then approval reconciliation, for member name alone. It is
// meant for a member that became available after the Node started (the Router's
// OnAvailable), so it may run while Run is ingesting: it takes mu like every writer, and
// ingests nothing and never waits on the event stream while holding it, so it cannot
// deadlock with Ingest. It does nothing and returns nil when the provider has no members or
// name is not available now. A failed recovery returns its error without reconciling.
func (s *Service) RecoverMember(ctx context.Context, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ok := s.prov.(Members)
	if !ok {
		return nil
	}
	// Reconcile only after a clean recovery, the rule nodeapp applies at startup: a command a
	// failed recovery left DISPATCHED keeps its permission pending, and expiring it would take
	// the approval card away while the command stays open.
	if err := s.forMember(ctx, m, name, s.recoverWith); err != nil {
		return err
	}
	return s.forMember(ctx, m, name, s.reconcileWith)
}

// forMember runs run over the rows member name owns, against that member alone, and
// wraps its error with the member's name. A member that is not available is skipped. mu is
// held.
func (s *Service) forMember(ctx context.Context, m Members, name string,
	run func(context.Context, provider.Provider, string, func(events.Event) bool) error) error {
	p, ok := m.Member(name)
	if !ok {
		return nil
	}
	if err := run(ctx, p, name, func(ev events.Event) bool { return owns(m, name, ev) }); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

// owns reports whether member name owns the row ev: the row's own provider when it has one,
// else the member owning its session. A row with neither belongs to no member.
func owns(m Members, name string, ev events.Event) bool {
	if ev.Provider != "" {
		return ev.Provider == name
	}
	o, ok := m.Owner(ev.SessionID)
	return ok && o == name
}

// recoverWith is the recovery of one provider p over the rows keep accepts (nil keeps all).
// Every row it writes carries prov, or, when prov is "", the provider of the row it recovers.
// mu is held.
func (s *Service) recoverWith(ctx context.Context, p provider.Provider, prov string, keep func(events.Event) bool) error {
	if !p.Capabilities().PermissionsDurable {
		return s.recoverNonDurable(ctx, prov, keep)
	}
	stranded, err := s.store.DispatchedCommands(ctx)
	if err != nil {
		return err
	}
	stranded = kept(stranded, keep)
	if len(stranded) == 0 {
		return nil
	}
	// Both reads are resolved before any transaction opens: the store holds one
	// connection, so a Store read inside one would deadlock. The two queries answer for
	// the whole world at once, which is why they are made once and not per command. The
	// budget is per provider: a slow member cannot eat another's.
	tctx, cancel := context.WithTimeout(ctx, cmp.Or(s.RecoveryTimeout, 10*time.Second))
	defer cancel()
	unresolved, err := p.UnresolvedPermissions(tctx)
	if err != nil {
		return err
	}
	status, err := p.SessionStatusMap(tctx)
	if err != nil {
		return err
	}
	// Only sessions that are not busy can have ended in an error while the Node was
	// down; a busy one finishes through the live stream.
	var cands []string
	for _, ev := range stranded {
		if status[ev.SessionID] != "busy" && !slices.Contains(cands, ev.SessionID) {
			cands = append(cands, ev.SessionID)
		}
	}
	var failed map[string]json.RawMessage
	if len(cands) > 0 {
		if failed, err = p.SessionErrors(tctx, cands); err != nil {
			return err
		}
	}
	var errs []error
	for _, ev := range stranded {
		if err := s.recover(ctx, ev, cmp.Or(prov, ev.Provider), unresolved, status, failed); err != nil {
			errs = append(errs, err) // one bad command must not strand the rest
		}
	}
	return errors.Join(errs...)
}

// kept is the rows keep accepts; a nil keep accepts all.
func kept(evs []events.Event, keep func(events.Event) bool) []events.Event {
	if keep == nil {
		return evs
	}
	return slices.DeleteFunc(evs, func(ev events.Event) bool { return !keep(ev) })
}

// expiredReplyRaw is the Raw of the synthetic provider.permission.replied that ReconcileApprovals
// appends: it marks a reply no human or agent made.
var expiredReplyRaw = json.RawMessage(`{"synthetic":true,"reason":"expired"}`)

// ReconcileApprovals expires the approvals the provider no longer holds. Run it once after
// RunRecovery and before the Node answers any request. For every permission the log still
// lists as pending (Store.Pending) and the provider does not list as unresolved, it appends one
// synthetic provider.permission.replied row, each on its own transaction, so a crash part-way
// leaves the rest for the next start.
//
// It never moves, creates or completes a command: it does not go through advance, because a
// stale ACKNOWLEDGED row must not be completed by an event nobody observed. If the provider
// query fails or times out nothing is written and the error is returned (a failing query is
// never read as "everything resolved"); the caller logs it and the next start retries. mu is
// held, so no event is ingested between the query and the appends.
//
// When the provider has members (Members), it runs once per available member, against that
// member's own list, over only the approvals whose asked row that member owns (owns): the
// union would fail whole on one member's failure, and a down member's approvals must not be
// expired because it cannot answer. A member's failure never stops the others.
func (s *Service) ReconcileApprovals(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ok := s.prov.(Members)
	if !ok {
		return s.reconcileWith(ctx, s.prov, "", nil)
	}
	var errs []error
	for _, name := range m.Available() {
		if err := s.forMember(ctx, m, name, s.reconcileWith); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// reconcileWith expires the approvals keep accepts (nil keeps all) that p no longer holds.
// keep is asked about the approval's asked row. Every row it writes carries prov, or, when
// prov is "", the provider of the asked row. mu is held.
func (s *Service) reconcileWith(ctx context.Context, p provider.Provider, prov string, keep func(events.Event) bool) error {
	tctx, cancel := context.WithTimeout(ctx, cmp.Or(s.RecoveryTimeout, 10*time.Second))
	defer cancel()
	unresolved, err := p.UnresolvedPermissions(tctx)
	if err != nil {
		return err
	}
	_, pending, err := s.store.Pending(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, a := range pending {
		if slices.Contains(unresolved, a.PermissionID) {
			continue
		}
		// The asked row is read first, outside any transaction, because Approval carries
		// neither the project nor the provider and the store holds one connection.
		asked, ok, err := s.store.FindByPermission(ctx, "provider.permission.asked", a.PermissionID)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if !ok {
			asked = events.Event{SessionID: a.SessionID} // owned through its session, if at all
		}
		if keep != nil && !keep(asked) {
			continue
		}
		if !ok {
			errs = append(errs, fmt.Errorf("permission %s has no asked row", a.PermissionID))
			continue
		}
		if err := s.expire(ctx, a, asked, cmp.Or(prov, asked.Provider)); err != nil {
			errs = append(errs, err) // one bad approval must not strand the rest
		}
	}
	return errors.Join(errs...)
}

// expire appends the synthetic replied row of one approval, from prov, in the project of its
// asked row.
func (s *Service) expire(ctx context.Context, a events.Approval, asked events.Event, prov string) error {
	// Provider rows carry no correlation or causation id (see Ingest); the permission id links
	// this row to its asked row.
	if _, err := s.append(ctx, nil, "provider."+provider.PermissionReplied, prov, asked.ProjectID, a.SessionID, "", 0,
		struct {
			SessionID    string          `json:"session_id"`
			PermissionID string          `json:"permission_id"`
			Raw          json.RawMessage `json:"raw"`
		}{a.SessionID, a.PermissionID, expiredReplyRaw}); err != nil {
		return err
	}
	if s.afterReconcileAppend != nil {
		s.afterReconcileAppend()
	}
	return nil
}

// recoverNonDurable is the recovery of a provider whose pending permissions do not survive
// a Node restart (Capabilities().PermissionsDurable is false). After the restart no agent
// process exists, so no reply can reach one and nothing can finish the request: a command
// left DISPATCHED, ACKNOWLEDGED or EXECUTING would otherwise stay open forever, or be falsely
// SUCCEEDED by the next prompt's busy/idle. Each is failed on its own transaction, citing its
// newest row. It makes no provider query of any kind, so an unreachable provider cannot block
// it. REQUESTED and ACCEPTED have no edge to FAILED and are left alone. Only the commands
// keep accepts (nil keeps all) are touched; each row carries prov, or, when prov is "", the
// provider of the command's newest row. mu is held.
func (s *Service) recoverNonDurable(ctx context.Context, prov string, keep func(events.Event) bool) error {
	open, err := s.store.OpenAllCommands(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, ev := range kept(open, keep) {
		if err := s.failInterrupted(ctx, ev, cmp.Or(prov, ev.Provider)); err != nil {
			errs = append(errs, err) // one bad command must not strand the rest
		}
	}
	return errors.Join(errs...)
}

// failInterrupted commits one open command as FAILED recovery_interrupted, citing ev.Seq,
// its row from prov.
func (s *Service) failInterrupted(ctx context.Context, ev events.Event, prov string) error {
	var p payload
	if err := json.Unmarshal(ev.Payload, &p); err != nil {
		return err
	}
	if !Can(p.State, Failed) {
		return nil
	}
	c := &cmd{payload: p, session: ev.SessionID, project: ev.ProjectID, provider: prov}
	tx, err := s.store.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := s.step(ctx, tx, c, Failed, ev.Seq, fail("recovery_interrupted",
		"the agent process ended when the Node stopped; the request is gone")); err != nil {
		return err
	}
	if err := s.store.Commit(tx); err != nil {
		return err
	}
	if s.afterRecoveryCommit != nil {
		s.afterRecoveryCommit()
	}
	return nil
}

// recover commits one stranded command on its own. Everything it needs is in ev (the
// newest DISPATCHED row, so no Store read is needed and none may be made once its
// transaction opens) and in the truth already queried under mu. Every row it writes cites
// ev.Seq, the stranded DISPATCHED row, and carries prov.
func (s *Service) recover(ctx context.Context, ev events.Event, prov string, unresolved []string, status map[string]string, failed map[string]json.RawMessage) error {
	var p payload
	if err := json.Unmarshal(ev.Payload, &p); err != nil {
		return err
	}
	c := &cmd{payload: p, session: ev.SessionID, project: ev.ProjectID, provider: prov}
	tx, err := s.store.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	switch {
	case slices.Contains(unresolved, p.PermissionID):
		// The reply never landed. Sending it now would race a human answering the same
		// question, so record the interruption and leave the permission approvable.
		if err := s.step(ctx, tx, c, Failed, ev.Seq, fail("recovery_interrupted",
			"the reply never reached the provider; approve again to retry")); err != nil {
			return err
		}
	case status[ev.SessionID] == "busy":
		// Still working: bridge to ACKNOWLEDGED and write no terminal state, because the
		// live stream completes the command from the next status event.
		if err := s.step(ctx, tx, c, Acknowledged, ev.Seq, nil); err != nil {
			return err
		}
	default: // idle, or absent from the status map, which counts as idle
		if err := s.step(ctx, tx, c, Acknowledged, ev.Seq, nil); err != nil {
			return err
		}
		// advance steps through EXECUTING because the replied event never arrived here,
		// and DISPATCHED cannot reach SUCCEEDED directly. A session that ended in an
		// error fails the command instead, exactly as the live session.error would.
		done := provider.Event{Type: provider.SessionStatus,
			SessionID: ev.SessionID, Raw: []byte(`{"status":{"type":"idle"}}`)}
		if e := failed[ev.SessionID]; e != nil {
			raw, _ := json.Marshal(map[string]json.RawMessage{"error": e})
			done = provider.Event{Type: provider.SessionError, SessionID: ev.SessionID, Raw: raw}
		}
		if err := s.advance(ctx, tx, c, done, ev.Seq); err != nil {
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

// providerFailed records a failed provider call (opName is "prompt" or "abort") as node.error
// under the call's operation id opID, citing the node.prompt / node.abort row cause, and returns
// err as ErrProvider.
func (s *Service) providerFailed(ctx context.Context, opName, project, session, opID string, cause int64, err error) error {
	if _, werr := s.nodeEvent(ctx, "node.error", project, session, opID, cause, map[string]string{"op": opName, "message": err.Error()}); werr != nil {
		return werr
	}
	return fmt.Errorf("%w: %w", ErrProvider, err)
}

// Prompt records the prompt text verbatim as node.prompt, then sends it to the
// provider; provider events that follow therefore come after node.prompt. mu is held
// across SendPrompt. No command is created. The call gets one operation id ("op-..."), the
// correlation id of node.prompt (which cites nothing) and of the node.error a provider failure
// is recorded as, which cites the node.prompt row; the failure is returned as ErrProvider.
func (s *Service) Prompt(ctx context.Context, sessionID, text string) error {
	_, _, err := s.PromptKeyed(ctx, "", sessionID, text)
	return err
}

// opOutcome reports how the operation origin opened ended (mu held; never inside a transaction):
// ErrProvider carrying the recorded message when a node.error exists under its operation id, nil
// otherwise. A replay returns it so the caller sees the original failure again, not a success.
func (s *Service) opOutcome(ctx context.Context, origin events.Event) error {
	rows, err := s.store.ByCorrelation(ctx, origin.CorrelationID, origin.Seq, 0)
	if err != nil {
		return err
	}
	for _, e := range rows {
		if e.Type == "node.error" {
			var p struct {
				Message string `json:"message"`
			}
			json.Unmarshal(e.Payload, &p) // a malformed payload just yields an empty message
			return fmt.Errorf("%w: %s", ErrProvider, p.Message)
		}
	}
	return nil
}

// PromptKeyed is Prompt under an Idempotency-Key and returns the operation id. A non-empty key
// already stored for the same session and text replays: nothing is written, the provider is not
// called, the first call's id comes back with replayed=true, and a provider failure the first call
// recorded is reported again (ErrProvider). The same key with another session, another text or
// another kind of operation is ErrIdempotencyConflict. The key is stored on node.prompt only.
func (s *Service) PromptKeyed(ctx context.Context, key, sessionID, text string) (op string, replayed bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	origin, replayed, err := s.replay(ctx, key, "node.prompt", func(e events.Event) bool {
		var p promptPayload // a row with Project was stored by a creation: another kind of request
		return e.SessionID == sessionID && json.Unmarshal(e.Payload, &p) == nil && p.Text == text && p.Project == ""
	})
	if err != nil {
		return "", false, err
	}
	if replayed {
		return origin.CorrelationID, true, s.opOutcome(ctx, origin)
	}
	// Resolved before any write and never inside a transaction (one connection).
	proj, err := s.store.SessionProject(ctx, sessionID)
	if err != nil {
		return "", false, err
	}
	op = newID("op-")
	m := map[string]string{"text": text}
	if key != "" { // "" is a real value in ux_idem_key
		m["idempotency_key"] = key
	}
	p, err := s.nodeEvent(ctx, "node.prompt", proj, sessionID, op, 0, m)
	if err != nil {
		return "", false, err
	}
	if err := s.callProvider(ctx, func(c context.Context) error { return s.prov.SendPrompt(c, sessionID, text) }); err != nil {
		return op, false, s.providerFailed(ctx, "prompt", proj, sessionID, op, p, err)
	}
	return op, false, nil
}

// Abort records node.abort, then cancels every open command of the session (reason
// "aborted"), each CANCELLED row citing node.abort, in one transaction, then calls the
// provider abort, all under mu. The provider call stays outside the transaction so no
// tx is held open across provider HTTP. The events the provider emits afterwards arrive
// through Ingest and change no command. The call gets one operation id ("op-..."), the
// correlation id of node.abort (which cites nothing; the CANCELLED rows keep their command id)
// and of the node.error a provider failure is recorded as, which cites the node.abort row; the
// failure is returned as ErrProvider.
func (s *Service) Abort(ctx context.Context, sessionID string) error {
	_, _, err := s.AbortKeyed(ctx, "", sessionID)
	return err
}

// AbortKeyed is Abort under an Idempotency-Key and returns the operation id. A non-empty key
// already stored for the same session replays: nothing is written, nothing is cancelled (not even
// a command opened after the first call), the provider is not called, the first call's id comes
// back with replayed=true, and a provider failure the first call recorded is reported again
// (ErrProvider). The same key with another session or another kind of operation is
// ErrIdempotencyConflict. The key is stored on node.abort only; the CANCELLED rows carry none.
func (s *Service) AbortKeyed(ctx context.Context, key, sessionID string) (op string, replayed bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// The replay check comes before openCmds: a replay must not even look at the open commands.
	origin, replayed, err := s.replay(ctx, key, "node.abort", func(e events.Event) bool { return e.SessionID == sessionID })
	if err != nil {
		return "", false, err
	}
	if replayed {
		return origin.CorrelationID, true, s.opOutcome(ctx, origin)
	}
	// Resolved before the transaction opens: the store holds one connection, so a Store
	// read inside it would deadlock.
	cs, err := s.openCmds(ctx, sessionID)
	if err != nil {
		return "", false, err
	}
	proj, err := s.store.SessionProject(ctx, sessionID)
	if err != nil {
		return "", false, err
	}
	owner := s.ownerOf(sessionID) // not a Store read, but resolved here like one: nothing is looked up inside tx
	tx, err := s.store.Begin(ctx)
	if err != nil {
		return "", false, err
	}
	defer tx.Rollback()
	op = newID("op-")
	m := map[string]string{"session_id": sessionID}
	if key != "" { // "" is a real value in ux_idem_key
		m["idempotency_key"] = key
	}
	a, err := s.append(ctx, tx, "node.abort", owner, proj, sessionID, op, 0, m)
	if err != nil {
		return "", false, err
	}
	for _, c := range cs {
		if err := s.step(ctx, tx, c, Cancelled, a, func(p *payload) { p.Reason = "aborted" }); err != nil {
			return "", false, err
		}
	}
	if s.injectFault != nil {
		if err := s.injectFault(); err != nil {
			return "", false, err
		}
	}
	if err := s.store.Commit(tx); err != nil {
		return "", false, err
	}
	if err := s.callProvider(ctx, func(c context.Context) error { return s.prov.Abort(c, sessionID) }); err != nil {
		return op, false, s.providerFailed(ctx, "abort", proj, sessionID, op, a, err)
	}
	return op, false, nil
}

// Approve runs a reply_permission command for permissionID and returns its id.
// A permission the log already settles, or that a command for it is still holding, is
// REJECTED already_resolved without reaching the provider. A provider
// ErrAlreadyResolved ends it REJECTED already_resolved, any other provider failure
// ends it FAILED; only infrastructure errors are returned.
func (s *Service) Approve(ctx context.Context, permissionID string, r provider.Reply) (string, error) {
	id, _, err := s.ApproveKeyed(ctx, "", permissionID, r)
	return id, err
}

// replay finds the operation key already names (mu held; never inside a transaction). found is
// false when key is "" or unused. A stored row of another type than typ, or one same rejects,
// belongs to a different request and yields ErrIdempotencyConflict.
func (s *Service) replay(ctx context.Context, key, typ string, same func(events.Event) bool) (origin events.Event, found bool, err error) {
	if key == "" {
		return events.Event{}, false, nil
	}
	origin, found, err = s.store.FindByIdempotencyKey(ctx, key)
	if err != nil || !found {
		return events.Event{}, false, err
	}
	if origin.Type != typ || !same(origin) {
		return events.Event{}, false, ErrIdempotencyConflict
	}
	return origin, true, nil
}

// ApproveKeyed is Approve under an Idempotency-Key. A non-empty key already stored for the same
// permission and reply replays: nothing is written, the provider is not called, the first
// command's id comes back with replayed=true, and the caller reads the command's CURRENT state
// (a replay after FAILED reports FAILED, it never retries). The same key with another
// permission, reply or kind of operation is ErrIdempotencyConflict. The key is looked up before
// the permission, so an unknown permission writes nothing and does not spend it; a new key is
// the only way to retry. The key is stored on the REQUESTED row only.
func (s *Service) ApproveKeyed(ctx context.Context, key, permissionID string, r provider.Reply) (id string, replayed bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	origin, replayed, err := s.replay(ctx, key, transitioned, func(e events.Event) bool {
		var p payload
		return json.Unmarshal(e.Payload, &p) == nil && p.PermissionID == permissionID && p.Reply == r
	})
	if err != nil {
		return "", false, err
	}
	if replayed {
		return origin.CorrelationID, true, nil
	}
	asked, ok, err := s.store.FindByPermission(ctx, "provider.permission.asked", permissionID)
	if err != nil {
		return "", false, err
	}
	if !ok {
		return "", false, fmt.Errorf("%w: %q", ErrUnknownPermission, permissionID)
	}
	// The uniqueness check: a second approval of a live permission must lose, and only
	// mu plus this read make that certain.
	resolved, err := s.resolved(ctx, permissionID)
	if err != nil {
		return "", false, err
	}
	c := &cmd{payload: payload{CommandID: newID("cmd-"), Kind: kind, PermissionID: permissionID, Reply: r},
		session: asked.SessionID, project: asked.ProjectID, provider: s.ownerOf(asked.SessionID)}
	// An empty key is a real value in ux_idem_key; omitempty on the field keeps keyless rows free of it.
	withKey := func(p *payload) { p.IdempotencyKey = key }

	tx, err := s.store.Begin(ctx)
	if err != nil {
		return "", false, err
	}
	defer tx.Rollback()
	if err := s.step(ctx, tx, c, Requested, asked.Seq, withKey); err != nil {
		return "", false, err
	}
	if resolved {
		if err := s.step(ctx, tx, c, Rejected, c.lastSeq, func(p *payload) { p.Reason = "already_resolved" }); err != nil {
			return "", false, err
		}
	} else {
		if err := s.step(ctx, tx, c, Accepted, c.lastSeq, nil); err != nil {
			return "", false, err
		}
		if err := s.step(ctx, tx, c, Dispatched, c.lastSeq, nil); err != nil {
			return "", false, err
		}
	}
	if err := s.store.Commit(tx); err != nil {
		return "", false, err
	}
	if resolved {
		return c.CommandID, false, nil
	}
	if err := s.callProvider(ctx, func(cc context.Context) error { return s.prov.ReplyPermission(cc, c.session, permissionID, r) }); err != nil {
		if errors.Is(err, provider.ErrAlreadyResolved) {
			if err := s.step(ctx, nil, c, Rejected, c.lastSeq, func(p *payload) { p.Reason = "already_resolved" }); err != nil {
				return c.CommandID, false, err
			}
			s.notifySettled(ctx, c.session, permissionID)
			return c.CommandID, false, nil
		}
		return c.CommandID, false, s.step(ctx, nil, c, Failed, c.lastSeq, fail("provider_error", err.Error()))
	}
	return c.CommandID, false, s.step(ctx, nil, c, Acknowledged, c.lastSeq, nil)
}
