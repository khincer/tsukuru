package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"sync"
)

// ErrSessionCollision is returned (wrapped) for a session id that two members reported:
// routing it to either could act on the wrong agent, so every call is refused.
var ErrSessionCollision = errors.New("provider: session id reported by two providers")

// ErrUnavailable is returned (wrapped) when the member owning a session is unavailable.
var ErrUnavailable = errors.New("provider: provider unavailable")

// Member is one named provider behind a Router.
type Member struct {
	Name string
	P    Provider
}

// RouterOptions configures a Router. A nil Log discards.
type RouterOptions struct {
	Log *slog.Logger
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
	members []Member // fixed at construction; read without the lock
	log     *slog.Logger

	// mu guards owner and colliding. It is never held while a member is called.
	mu        sync.Mutex
	owner     map[string]owned
	colliding map[string]bool
}

// NewRouter returns a Router over members, in that order.
func NewRouter(members []Member, opts RouterOptions) *Router {
	log := opts.Log
	if log == nil {
		log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	return &Router{members: slices.Clone(members), log: log,
		owner: map[string]owned{}, colliding: map[string]bool{}}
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
	o, ok := r.owner[sessionID]
	return o.member, ok
}

// available reports whether member name can take calls. Every member can until
// connection state exists.
func (r *Router) available(string) bool { return true }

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
	o, ok := r.owner[sessionID]
	coll := r.colliding[sessionID]
	r.mu.Unlock()
	switch {
	case coll:
		return nil, fmt.Errorf("%w: %s", ErrSessionCollision, sessionID)
	case !ok:
		return nil, fmt.Errorf("%w: %s", ErrSessionNotFound, sessionID)
	}
	p, ok := r.Member(o.member)
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrUnavailable, o.member)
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

// Connect is not implemented yet.
func (r *Router) Connect(context.Context) (<-chan Event, error) {
	return nil, errors.New("provider: router Connect not implemented")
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
		o, ok := r.owner[sid]
		if !ok || r.colliding[sid] {
			continue
		}
		if _, seen := byOwner[o.member]; !seen {
			order = append(order, o.member)
		}
		byOwner[o.member] = append(byOwner[o.member], sid)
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
