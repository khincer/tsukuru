package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"
)

// ErrSessionCollision is returned (wrapped) for a session id that two members reported:
// routing it to either could act on the wrong agent, so every call is refused.
var ErrSessionCollision = errors.New("provider: session id reported by two providers")

// ErrUnavailable is returned (wrapped) when the member owning a session is unavailable.
var ErrUnavailable = errors.New("provider: provider unavailable")

// ErrUnsupportedVersion is matched (errors.Is) by a member's Connect refusal of the agent's
// version; the Router reports it as "unsupported version".
var ErrUnsupportedVersion = errors.New("provider: unsupported version")

// ErrCredentialRejected is matched by a member's Connect refusal of its credential; the
// Router reports it as "credential rejected".
var ErrCredentialRejected = errors.New("provider: credential rejected")

// Member is one named provider behind a Router.
type Member struct {
	Name string
	P    Provider
}

// RouterOptions configures a Router. A nil Log discards; a zero Retry is 30 s; a nil
// After uses time.AfterFunc; a nil OnAvailable does nothing.
type RouterOptions struct {
	Log *slog.Logger
	// Retry is how long after a failed Connect a member is tried again.
	Retry time.Duration
	// After schedules f after d; tests inject one they fire by hand.
	After func(d time.Duration, f func()) Stopper
	// OnAvailable is called once each time a member becomes available, in its own
	// goroutine, once the member's events are being forwarded. No Router lock is held.
	OnAvailable func(name string)
}

// Stopper cancels a scheduled callback; *time.Timer is one.
type Stopper interface{ Stop() bool }

// Status is a member's connection state. Reason is fixed text, never the member's error.
type Status struct {
	Name    string `json:"name"`
	State   string `json:"status"` // "available" or "unavailable"
	Reason  string `json:"reason,omitempty"`
	Version string `json:"version,omitempty"`
}

// Unavailable reasons.
const (
	reasonUnreachable  = "not reachable"
	reasonUnsupported  = "not supported on this system"
	reasonVersion      = "unsupported version"
	reasonCredential   = "credential rejected"
	reasonDisconnected = "disconnected"
)

// reasonFor is the fixed reason for a member's Connect error.
func reasonFor(err error) string {
	switch {
	case errors.Is(err, ErrUnsupportedVersion):
		return reasonVersion
	case errors.Is(err, ErrCredentialRejected):
		return reasonCredential
	case errors.Is(err, errors.ErrUnsupported):
		return reasonUnsupported
	}
	return reasonUnreachable
}

// conn is a member's connection state, guarded by Router.mu.
type conn struct {
	up     bool
	reason string  // why it is unavailable; "" while up
	logged string  // the reason last logged, so a repeated failure is not logged again
	retry  Stopper // the scheduled retry, if any
}

// owned is who a session belongs to. A seeded owner comes from the event log and yields
// to a member's own listing or event; a claimed one does not.
type owned struct {
	member string
	seeded bool
}

// Router is a Provider over several members: session calls go to the member that owns
// the session, listings are the union over the members.
type Router struct {
	members     []Member // fixed at construction; read without the lock
	log         *slog.Logger
	retry       time.Duration
	after       func(time.Duration, func()) Stopper
	onAvailable func(string)

	// mu guards owner, colliding, conns, connected and closing. It is never held while a
	// member is called or an event is sent.
	mu        sync.Mutex
	owner     map[string]owned
	colliding map[string]bool
	conns     map[string]*conn
	connected bool
	closing   bool // ctx is done: no attempt starts, no retry is scheduled

	// Set by Connect before any attempt starts.
	ctx context.Context
	out chan Event
	wg  sync.WaitGroup // attempts and forwarders; out closes after them
}

// NewRouter returns a Router over members, in that order. Every member is unavailable
// until Connect connects it.
func NewRouter(members []Member, opts RouterOptions) *Router {
	r := &Router{members: slices.Clone(members), log: opts.Log, retry: opts.Retry, after: opts.After,
		onAvailable: opts.OnAvailable, owner: map[string]owned{}, colliding: map[string]bool{}, conns: map[string]*conn{}}
	if r.log == nil {
		r.log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if r.retry <= 0 {
		r.retry = 30 * time.Second
	}
	if r.after == nil {
		r.after = func(d time.Duration, f func()) Stopper { return time.AfterFunc(d, f) }
	}
	if r.onAvailable == nil {
		r.onAvailable = func(string) {}
	}
	for _, m := range r.members {
		r.conns[m.Name] = &conn{reason: reasonUnreachable}
	}
	return r
}

var _ Provider = (*Router)(nil)

// claim records that member reported sessionID. A report from a different member than
// the claimed owner makes the id colliding for good, logged once.
func (r *Router) claim(sessionID, member string) {
	r.mu.Lock()
	if r.colliding[sessionID] {
		r.mu.Unlock()
		return
	}
	o, ok := r.owner[sessionID]
	if !ok || o.seeded || o.member == member {
		r.owner[sessionID] = owned{member: member}
		r.mu.Unlock()
		return
	}
	r.colliding[sessionID] = true
	delete(r.owner, sessionID)
	r.mu.Unlock()
	r.log.Warn(ErrSessionCollision.Error(), "session", sessionID, "first", o.member, "second", member)
}

// Seed fills ownership, sessionID -> member name, for sessions not yet claimed by a
// listing or an event; a later claim replaces it.
func (r *Router) Seed(owners map[string]string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for sid, m := range owners {
		if _, ok := r.owner[sid]; !ok && !r.colliding[sid] {
			r.owner[sid] = owned{member: m, seeded: true}
		}
	}
}

// Owner reports the member owning sessionID; a colliding id has none.
func (r *Router) Owner(sessionID string) (string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.ownerLocked(sessionID)
}

// ownerLocked is the member owning sessionID: the listed, event-claimed or seeded one, else
// the derived one. A colliding id has none. mu is held.
func (r *Router) ownerLocked(sessionID string) (string, bool) {
	if r.colliding[sessionID] {
		return "", false
	}
	if o, ok := r.owner[sessionID]; ok {
		return o.member, true
	}
	return r.derived(sessionID)
}

// derived owns a session no listing, event or seed has claimed, such as one a log row
// written before rows named their provider points at and that has aged out of every
// listing: the sole configured member, else the member its id's shape names (a UUID is
// Claude's, a ses_ prefix OpenCode's) when that member is configured. It is computed, never
// stored, so a later claim still takes the session.
func (r *Router) derived(sessionID string) (string, bool) {
	if len(r.members) == 1 {
		return r.members[0].Name, true
	}
	var want string
	switch {
	case isUUID(sessionID):
		want = "claude"
	case strings.HasPrefix(sessionID, "ses_"):
		want = "opencode"
	default:
		return "", false
	}
	for _, m := range r.members {
		if m.Name == want {
			return want, true
		}
	}
	return "", false
}

// isUUID reports whether s is a UUID in its 8-4-4-4-12 hex form, in either case.
func isUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i, c := range s {
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		default:
			if !('0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F') {
				return false
			}
		}
	}
	return true
}

// available reports whether member name is connected.
func (r *Router) available(name string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	c, ok := r.conns[name]
	return ok && c.up
}

// Statuses reports every member's connection state in construction order.
func (r *Router) Statuses() []Status {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]Status, 0, len(r.members))
	for _, m := range r.members {
		s := Status{Name: m.Name, State: "unavailable", Reason: r.conns[m.Name].reason}
		if r.conns[m.Name].up {
			s.State = "available"
		}
		out = append(out, s)
	}
	return out
}

// Member returns the named member when it is available.
func (r *Router) Member(name string) (Provider, bool) {
	for _, m := range r.members {
		if m.Name == name && r.available(name) {
			return m.P, true
		}
	}
	return nil, false
}

// Available lists the available members' names in construction order.
func (r *Router) Available() []string {
	var out []string
	for _, m := range r.up() {
		out = append(out, m.Name)
	}
	return out
}

// up returns the available members in construction order.
func (r *Router) up() []Member {
	var out []Member
	for _, m := range r.members {
		if r.available(m.Name) {
			out = append(out, m)
		}
	}
	return out
}

// route resolves the member owning sessionID.
func (r *Router) route(sessionID string) (Provider, error) {
	r.mu.Lock()
	o, ok := r.ownerLocked(sessionID)
	coll := r.colliding[sessionID]
	r.mu.Unlock()
	switch {
	case coll:
		return nil, fmt.Errorf("%w: %s", ErrSessionCollision, sessionID)
	case !ok:
		return nil, fmt.Errorf("%w: %s", ErrSessionNotFound, sessionID)
	}
	p, ok := r.Member(o)
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrUnavailable, o)
	}
	return p, nil
}

// Capabilities is the OR of the available members' capabilities: the Router can do what
// at least one member can, and callers check per session where it matters.
func (r *Router) Capabilities() Capabilities {
	var c Capabilities
	for _, m := range r.up() {
		mc := m.P.Capabilities()
		c.StartSession = c.StartSession || mc.StartSession
		c.AlwaysReply = c.AlwaysReply || mc.AlwaysReply
		c.PermissionsDurable = c.PermissionsDurable || mc.PermissionsDurable
		c.Transcripts = c.Transcripts || mc.Transcripts
		c.QueuedPrompts = c.QueuedPrompts || mc.QueuedPrompts
		c.Usage = c.Usage || mc.Usage
	}
	return c
}

// Connect connects every member once, concurrently, and returns once each had its
// attempt; a member that failed is retried every Retry until ctx is done, and one whose
// stream closes while ctx is live is marked disconnected and not retried. A member's
// failure never fails Connect. The returned stream merges the members' events, each
// tagged with its member and claiming its session; it closes once ctx is done and every
// member's stream has closed.
func (r *Router) Connect(ctx context.Context) (<-chan Event, error) {
	r.mu.Lock()
	if r.connected {
		r.mu.Unlock()
		return nil, errors.New("provider: router already connected")
	}
	r.connected = true
	r.ctx, r.out = ctx, make(chan Event)
	r.mu.Unlock()

	var first sync.WaitGroup
	for _, m := range r.members {
		first.Go(func() { r.attempt(m) })
	}
	first.Wait()

	go func() {
		<-ctx.Done()
		r.mu.Lock()
		r.closing = true
		for _, c := range r.conns {
			if c.retry != nil {
				c.retry.Stop()
				c.retry = nil
			}
		}
		r.mu.Unlock()
		r.wg.Wait() // no attempt can start once closing is set, so Wait races no Add
		close(r.out)
	}()
	return r.out, nil
}

// attempt connects m once: on success it starts m's forwarder, claims m's listing and calls
// OnAvailable; on failure it marks m unavailable and schedules the next attempt.
func (r *Router) attempt(m Member) {
	r.mu.Lock()
	if r.closing || r.ctx.Err() != nil {
		r.mu.Unlock()
		return
	}
	r.wg.Add(1)
	r.conns[m.Name].retry = nil
	r.mu.Unlock()

	ch, err := m.P.Connect(r.ctx)
	if err != nil {
		r.down(m.Name, reasonFor(err))
		r.mu.Lock()
		if !r.closing {
			r.conns[m.Name].retry = r.after(r.retry, func() { r.attempt(m) })
		}
		r.mu.Unlock()
		r.wg.Done()
		return
	}
	r.mu.Lock()
	c := r.conns[m.Name]
	c.up, c.reason, c.logged = true, "", ""
	r.mu.Unlock()
	go r.forward(m.Name, ch)
	r.claimListing(m)
	go r.onAvailable(m.Name)
}

// claimListing claims every session m lists, once m has connected: before Connect returns
// on the first pass and before OnAvailable on every one, so recovery knows the owner of a
// session whose log rows name none. A failed listing leaves m available and is logged as
// fixed text. No lock is held while m is called.
func (r *Router) claimListing(m Member) {
	ss, err := m.P.Sessions(r.ctx)
	if err != nil {
		r.log.Warn("provider: listing sessions failed", "provider", m.Name) // fixed text: err may carry a URL
		return
	}
	for _, s := range ss {
		r.claim(s.ID, m.Name)
	}
}

// down marks member name unavailable for reason, logging only a change of reason. The
// line is fixed text: a member's error may carry a URL or a path.
func (r *Router) down(name, reason string) {
	r.mu.Lock()
	c := r.conns[name]
	c.up, c.reason = false, reason
	changed := c.logged != reason
	c.logged = reason
	r.mu.Unlock()
	if changed {
		r.log.Warn("provider unavailable", "provider", name, "reason", reason)
	}
}

// forward copies member name's events to the merged stream, tagged and claimed, until
// the member's stream closes. Once ctx is done, events are drained rather than sent, so
// a consumer that stopped reading cannot hold the stream open. It holds no lock while
// sending.
func (r *Router) forward(name string, ch <-chan Event) {
	defer r.wg.Done()
	for ev := range ch {
		ev.Provider = name
		if ev.SessionID != "" {
			r.claim(ev.SessionID, name) // a colliding id is still forwarded: only routing is refused
		}
		select {
		case r.out <- ev:
		case <-r.ctx.Done():
			for range ch {
			}
			return
		}
	}
	if r.ctx.Err() == nil {
		r.down(name, reasonDisconnected)
	}
}

func (r *Router) ReplyPermission(ctx context.Context, sessionID, permissionID string, rep Reply) error {
	p, err := r.route(sessionID)
	if err != nil {
		return err
	}
	return p.ReplyPermission(ctx, sessionID, permissionID, rep)
}

func (r *Router) SendPrompt(ctx context.Context, sessionID, text string) error {
	p, err := r.route(sessionID)
	if err != nil {
		return err
	}
	return p.SendPrompt(ctx, sessionID, text)
}

func (r *Router) Abort(ctx context.Context, sessionID string) error {
	p, err := r.route(sessionID)
	if err != nil {
		return err
	}
	return p.Abort(ctx, sessionID)
}

// CreateSessionOn creates a session on member name, which must be configured, available and
// able to start sessions; anything else is ErrUnavailable (wrapped, without the name, which
// comes from a client) and no member is called. An id the member returns, with or without
// an error, is claimed for name, so the session routes there before any listing names it.
func (r *Router) CreateSessionOn(ctx context.Context, name, dir, prompt string) (string, error) {
	p, ok := r.Member(name)
	if !ok || !p.Capabilities().StartSession {
		return "", fmt.Errorf("%w: cannot start a session", ErrUnavailable)
	}
	id, err := p.CreateSession(ctx, dir, prompt)
	if id != "" {
		r.claim(id, name)
	}
	return id, err
}

// CreateSession creates a session on the sole configured member; with several, the caller
// must name one through CreateSessionOn, so it is ErrUnavailable.
func (r *Router) CreateSession(ctx context.Context, dir, prompt string) (string, error) {
	if len(r.members) != 1 {
		return "", fmt.Errorf("%w: name the provider", ErrUnavailable)
	}
	return r.CreateSessionOn(ctx, r.members[0].Name, dir, prompt)
}

func (r *Router) Messages(ctx context.Context, sessionID string, limit int) ([]Message, error) {
	p, err := r.route(sessionID)
	if err != nil {
		return nil, err
	}
	return p.Messages(ctx, sessionID, limit)
}

func (r *Router) Usage(ctx context.Context, sessionID string) (*Usage, error) {
	p, err := r.route(sessionID)
	if err != nil {
		return nil, err
	}
	return p.Usage(ctx, sessionID)
}

// Sessions is the union of the available members' listings, each with Provider set. A
// listing claims its ids; colliding ids are left out. A member whose listing fails is
// logged and skipped, unless every member failed: then nothing is known and the joined
// error is returned rather than an empty list.
func (r *Router) Sessions(ctx context.Context) ([]Session, error) {
	type listing struct {
		name string
		ss   []Session
	}
	var got []listing
	var errs []error
	ms := r.up()
	for _, m := range ms {
		ss, err := m.P.Sessions(ctx)
		if err != nil {
			r.log.Warn("provider: listing sessions failed", "provider", m.Name) // fixed text: err may carry a URL
			errs = append(errs, fmt.Errorf("%s: %w", m.Name, err))
			continue
		}
		for _, s := range ss {
			r.claim(s.ID, m.Name)
		}
		got = append(got, listing{m.Name, ss})
	}
	if len(ms) > 0 && len(errs) == len(ms) {
		return nil, errors.Join(errs...)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	out := []Session{}
	for _, l := range got {
		for _, s := range l.ss {
			if !r.colliding[s.ID] {
				s.Provider = l.name
				out = append(out, s)
			}
		}
	}
	return out, nil
}

// SessionStatusMap is the union of the available members' maps, without colliding ids. A
// failing member is logged and skipped, unless every member failed: an empty map would
// read as every session idle.
func (r *Router) SessionStatusMap(ctx context.Context) (map[string]string, error) {
	out := map[string]string{}
	var errs []error
	ms := r.up()
	for _, m := range ms {
		st, err := m.P.SessionStatusMap(ctx)
		if err != nil {
			r.log.Warn("provider: session statuses failed", "provider", m.Name) // fixed text: err may carry a URL
			errs = append(errs, fmt.Errorf("%s: %w", m.Name, err))
			continue
		}
		for sid, s := range st {
			out[sid] = s
		}
	}
	if len(ms) > 0 && len(errs) == len(ms) {
		return nil, errors.Join(errs...)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for sid := range out {
		if r.colliding[sid] {
			delete(out, sid)
		}
	}
	return out, nil
}

// UnresolvedPermissions is the union over the available members. Any failure fails the
// whole query: a permission missing from the list would read as resolved.
func (r *Router) UnresolvedPermissions(ctx context.Context) ([]string, error) {
	var out []string
	for _, m := range r.up() {
		ps, err := m.P.UnresolvedPermissions(ctx)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", m.Name, err)
		}
		out = append(out, ps...)
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

// SessionErrors asks each owner about its own ids and merges the answers. Unowned and
// colliding ids are absent; an owner that fails or is unavailable fails the whole query,
// since a missing id would read as no failure.
func (r *Router) SessionErrors(ctx context.Context, sessionIDs []string) (map[string]json.RawMessage, error) {
	byOwner := map[string][]string{}
	var order []string
	r.mu.Lock()
	for _, sid := range sessionIDs {
		o, ok := r.ownerLocked(sid)
		if !ok {
			continue
		}
		if _, seen := byOwner[o]; !seen {
			order = append(order, o)
		}
		byOwner[o] = append(byOwner[o], sid)
	}
	r.mu.Unlock()
	out := map[string]json.RawMessage{}
	for _, name := range order {
		p, ok := r.Member(name)
		if !ok {
			return nil, fmt.Errorf("%w: %s", ErrUnavailable, name)
		}
		errs, err := p.SessionErrors(ctx, byOwner[name])
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		for sid, e := range errs {
			out[sid] = e
		}
	}
	return out, nil
}
