// Package fake is a deterministic in-memory Provider: no timers, no wall clock.
// Its event order mirrors real OpenCode: busy, asked, (TUI|reply) replied, idle.
package fake

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strconv"
	"sync"

	"tsukuru/node/internal/provider"
)

type Call struct {
	Method, SessionID, PermissionID, Text string
	Reply                                 provider.Reply
	Dir                                   string // CreateSession only
}

type Fake struct {
	Calls []Call
	// OnReply scripts what a reply releases; an error forces the reply to fail.
	OnReply func(Call) ([]provider.Event, error)
	// OnPrompt scripts what a prompt triggers; an error forces SendPrompt to fail.
	// Like OnReply it runs with the fake's lock held, so it must not call the fake.
	OnPrompt func(Call) ([]provider.Event, error)
	// SessionsErr, when set, makes Sessions fail.
	SessionsErr error
	// UnresolvedPermissionsErr and SessionStatusMapErr, when set, make the matching
	// truth query fail; recovery degradation tests drive them through these.
	UnresolvedPermissionsErr error
	SessionStatusMapErr      error
	// SessionErrorsErr, when set, makes SessionErrors fail.
	SessionErrorsErr error
	// MessagesErr, when set, makes Messages fail (after the ctx check).
	MessagesErr error
	// UsageErr, when set, makes Usage fail (after the ctx check).
	UsageErr error
	// CreateSessionErr, when set, makes CreateSession fail before any session exists.
	CreateSessionErr error
	// SessionPrefix names the sessions CreateSession creates (prefix + 1, 2, ...); "" means
	// "fake-ses-". Two fakes behind one Router need different prefixes.
	SessionPrefix string

	mu       sync.Mutex // guards Calls, pending, replied, closed, ch, sessions, status, prompts, msgs and usage
	ch       chan provider.Event
	pending  map[string]string // permission id -> session id
	replied  map[string]bool
	closed   bool
	sessions []provider.Session         // seeded first, then sessions first seen through Ask
	status   map[string]string          // session id -> busy|idle, from the status events emitted
	errs     map[string]json.RawMessage // session id -> error of its newest run, from session.error events
	prompts  int
	created  int                           // sessions CreateSession made
	msgs     map[string][]provider.Message // session id -> transcript, oldest first
	usage    map[string]*provider.Usage    // session id -> seeded usage (nil value: known, no data)
	caps     provider.Capabilities         // set by New; SetCapabilities overrides it
}

func New() *Fake {
	f := &Fake{ch: make(chan provider.Event, 64), pending: map[string]string{}, replied: map[string]bool{},
		status: map[string]string{}, errs: map[string]json.RawMessage{}, msgs: map[string][]provider.Message{},
		usage: map[string]*provider.Usage{},
		caps:  provider.Capabilities{StartSession: true, PermissionsDurable: true, Transcripts: true, QueuedPrompts: true, Usage: true}}
	f.OnReply = func(c Call) ([]provider.Event, error) {
		return []provider.Event{
			{Type: provider.PermissionReplied, SessionID: c.SessionID, PermissionID: c.PermissionID},
			status(c.SessionID, "idle"),
		}, nil
	}
	f.OnPrompt = func(c Call) ([]provider.Event, error) { // a prompt starts a run that asks for a permission
		return []provider.Event{
			status(c.SessionID, "busy"),
			{Type: provider.PermissionAsked, SessionID: c.SessionID, PermissionID: "p-" + strconv.Itoa(f.prompts)},
		}, nil
	}
	return f
}

// Capabilities reports the fake's capabilities: session creation, durable permissions,
// transcripts, queued prompts and usage, and no AlwaysReply, unless a test overrode them.
func (f *Fake) Capabilities() provider.Capabilities {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.caps
}

// SetCapabilities overrides the capabilities, so tests can drive both recovery rules.
func (f *Fake) SetCapabilities(c provider.Capabilities) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.caps = c
}

func status(sid, t string) provider.Event {
	return provider.Event{Type: provider.SessionStatus, SessionID: sid, Raw: []byte(`{"status":{"type":"` + t + `"}}`)}
}

// emit queues an event (mu held) and remembers the session status it carries, so
// SessionStatusMap answers from the same script the consumer sees. It panics if the
// buffer is full and drops events after close.
func (f *Fake) emit(ev provider.Event) {
	if f.closed {
		return
	}
	if i := slices.IndexFunc(f.sessions, func(s provider.Session) bool { return s.ID == ev.SessionID }); i >= 0 && ev.ProjectID == "" {
		ev.ProjectID = f.sessions[i].ProjectID
	}
	if ev.Type == provider.SessionStatus && ev.SessionID != "" {
		var s struct {
			Status struct{ Type string }
		}
		if json.Unmarshal(ev.Raw, &s) == nil && s.Status.Type != "" {
			f.status[ev.SessionID] = s.Status.Type
			if s.Status.Type == "busy" {
				delete(f.errs, ev.SessionID) // a new run: its newest message is clean
			}
		}
	}
	if ev.Type == provider.SessionError && ev.SessionID != "" {
		var e struct{ Error json.RawMessage }
		if json.Unmarshal(ev.Raw, &e) == nil && len(e.Error) > 0 {
			f.errs[ev.SessionID] = e.Error
		}
	}
	select {
	case f.ch <- ev:
	default:
		panic("fake: event buffer full")
	}
}

// Emit queues an event; it panics if the buffer is full.
func (f *Fake) Emit(ev provider.Event) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.emit(ev)
}

// Ask simulates the agent asking for a permission: session busy, then permission.asked.
func (f *Fake) Ask(sid, pid string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pending[pid] = sid
	f.see(sid)
	f.emit(status(sid, "busy"))
	f.emit(provider.Event{Type: provider.PermissionAsked, SessionID: sid, PermissionID: pid})
}

// ResolveExternally simulates the TUI answering pid: only permission.replied is emitted.
func (f *Fake) ResolveExternally(pid string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.replied[pid] = true
	f.emit(provider.Event{Type: provider.PermissionReplied, SessionID: f.pending[pid], PermissionID: pid})
}

// Connect returns the event channel, closed when ctx is done.
func (f *Fake) Connect(ctx context.Context) (<-chan provider.Event, error) {
	context.AfterFunc(ctx, func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		if !f.closed {
			f.closed = true
			close(f.ch)
		}
	})
	return f.ch, nil
}

// ReplyPermission answers pid once; a permission that is already resolved
// returns provider.ErrAlreadyResolved and records no Call.
func (f *Fake) ReplyPermission(_ context.Context, sid, pid string, r provider.Reply) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.replied[pid] {
		return provider.ErrAlreadyResolved
	}
	c := Call{Method: "ReplyPermission", SessionID: sid, PermissionID: pid, Reply: r}
	f.Calls = append(f.Calls, c)
	evs, err := f.OnReply(c)
	if err != nil {
		return err
	}
	f.replied[pid] = true
	for _, ev := range evs {
		f.emit(ev)
	}
	return nil
}

// SendPrompt records the call and emits what OnPrompt scripts; a permission it
// asks for becomes pending.
func (f *Fake) SendPrompt(_ context.Context, sid, text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := Call{Method: "SendPrompt", SessionID: sid, Text: text}
	f.Calls = append(f.Calls, c)
	f.prompts++
	evs, err := f.OnPrompt(c)
	if err != nil {
		return err
	}
	for _, ev := range evs {
		if ev.Type == provider.PermissionAsked {
			f.pending[ev.PermissionID] = ev.SessionID
		}
		f.emit(ev)
	}
	return nil
}

// CreateSession lists a new session (SessionPrefix + n) working in dir, records the call and
// then runs OnPrompt as SendPrompt does; a failing OnPrompt returns the id with its error.
// CreateSessionErr fails it before anything is added.
func (f *Fake) CreateSession(_ context.Context, dir, prompt string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.CreateSessionErr != nil {
		return "", f.CreateSessionErr
	}
	f.created++
	prefix := f.SessionPrefix
	if prefix == "" {
		prefix = "fake-ses-"
	}
	id := prefix + strconv.Itoa(f.created)
	f.sessions = append(f.sessions, provider.Session{ID: id, ProjectID: "fake", Directory: dir})
	f.Calls = append(f.Calls, Call{Method: "CreateSession", Dir: dir, Text: prompt})
	f.prompts++
	evs, err := f.OnPrompt(Call{Method: "SendPrompt", SessionID: id, Text: prompt})
	if err != nil {
		return id, err
	}
	for _, ev := range evs {
		if ev.Type == provider.PermissionAsked {
			f.pending[ev.PermissionID] = ev.SessionID
		}
		f.emit(ev)
	}
	return id, nil
}

// Abort mirrors the stub and the adapter: session.error (MessageAbortedError), idle,
// then replied for every permission of sid still pending (2+N events).
func (f *Fake) Abort(_ context.Context, sid string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Calls = append(f.Calls, Call{Method: "Abort", SessionID: sid})
	f.emit(provider.Event{Type: provider.SessionError, SessionID: sid,
		Raw: []byte(`{"error":{"name":"MessageAbortedError","data":{"message":"Aborted"}}}`)})
	f.emit(status(sid, "idle"))
	var pids []string
	for pid, owner := range f.pending {
		if owner == sid && !f.replied[pid] {
			pids = append(pids, pid)
		}
	}
	slices.Sort(pids)
	for _, pid := range pids {
		f.replied[pid] = true
		f.emit(provider.Event{Type: provider.PermissionReplied, SessionID: sid, PermissionID: pid})
	}
	return nil
}

// see lists sid as a session unless it already is (mu held).
func (f *Fake) see(sid string) {
	if !slices.ContainsFunc(f.sessions, func(s provider.Session) bool { return s.ID == sid }) {
		f.sessions = append(f.sessions, provider.Session{ID: sid, ProjectID: "fake"})
	}
}

// AddSession seeds a listed session.
func (f *Fake) AddSession(s provider.Session) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sessions = append(f.sessions, s)
}

// Sessions lists the seeded sessions, then those first seen through Ask; SessionsErr fails it.
func (f *Fake) Sessions(context.Context) ([]provider.Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.SessionsErr != nil {
		return nil, f.SessionsErr
	}
	return slices.Clone(f.sessions), nil
}

// UnresolvedPermissions lists the permissions asked and not yet resolved, sorted.
// It reads the same pending/replied state ReplyPermission maintains, so there is no
// second source of truth; UnresolvedPermissionsErr, when set, fails it instead.
func (f *Fake) UnresolvedPermissions(context.Context) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.UnresolvedPermissionsErr != nil {
		return nil, f.UnresolvedPermissionsErr
	}
	var pids []string
	for pid := range f.pending {
		if !f.replied[pid] {
			pids = append(pids, pid)
		}
	}
	slices.Sort(pids)
	return pids, nil
}

// SessionStatusMap reports the session statuses seen so far. A session with no status
// event is left out rather than reported idle: absence is what tells the caller it may
// treat the session as idle, so filling it in here would destroy that signal.
func (f *Fake) SessionStatusMap(context.Context) (map[string]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.SessionStatusMapErr != nil {
		return nil, f.SessionStatusMapErr
	}
	return maps.Clone(f.status), nil
}

// SessionErrors reports the error of the newest session.error emitted for each
// requested session, until it goes busy again; SessionErrorsErr fails it instead.
func (f *Fake) SessionErrors(_ context.Context, sids []string) (map[string]json.RawMessage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.SessionErrorsErr != nil {
		return nil, f.SessionErrorsErr
	}
	out := map[string]json.RawMessage{}
	for _, sid := range sids {
		if e, ok := f.errs[sid]; ok {
			out[sid] = e
		}
	}
	return out, nil
}

// SetMessages seeds the transcript of sid, oldest first, and lists the session.
func (f *Fake) SetMessages(sid string, ms []provider.Message) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.see(sid)
	f.msgs[sid] = cloneMessages(ms)
}

// Messages returns a copy of the newest limit seeded messages, oldest first. A session
// with no seeded transcript is unknown; a cancelled ctx wins over MessagesErr.
func (f *Fake) Messages(ctx context.Context, sid string, limit int) ([]provider.Message, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.MessagesErr != nil {
		return nil, f.MessagesErr
	}
	ms, ok := f.msgs[sid]
	if !ok {
		return nil, provider.ErrSessionNotFound
	}
	if limit <= 0 {
		return []provider.Message{}, nil
	}
	return cloneMessages(ms[max(0, len(ms)-limit):]), nil
}

// cloneMessages deep-copies ms so neither side can change the other's parts.
func cloneMessages(ms []provider.Message) []provider.Message {
	out := make([]provider.Message, len(ms))
	for i, m := range ms {
		m.Parts = slices.Clone(m.Parts)
		for j, p := range m.Parts {
			if p.Tool != nil {
				t := *p.Tool
				m.Parts[j].Tool = &t
			}
		}
		out[i] = m
	}
	return out
}

// SeedUsage seeds the usage of sid and lists the session; a nil u makes it a known
// session with no data. The value is deep-copied.
func (f *Fake) SeedUsage(sid string, u *provider.Usage) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.see(sid)
	f.usage[sid] = cloneUsage(u)
}

// Usage returns a copy of the seeded usage. A session that is neither seeded nor
// otherwise known is ErrSessionNotFound; a known one with no usage is nil, nil. A
// cancelled ctx wins over UsageErr.
func (f *Fake) Usage(ctx context.Context, sid string) (*provider.Usage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.UsageErr != nil {
		return nil, f.UsageErr
	}
	if u, ok := f.usage[sid]; ok {
		return cloneUsage(u), nil
	}
	if _, ok := f.msgs[sid]; ok {
		return nil, nil
	}
	return nil, provider.ErrSessionNotFound
}

// cloneUsage deep-copies u (nil stays nil) so neither side can change the other's pointers.
func cloneUsage(u *provider.Usage) *provider.Usage {
	if u == nil {
		return nil
	}
	c := *u
	for _, p := range []**int64{&c.InputTokens, &c.OutputTokens, &c.ReasoningTokens, &c.CacheReadTokens, &c.CacheWriteTokens} {
		if *p != nil {
			v := **p
			*p = &v
		}
	}
	if c.CostUSD != nil {
		v := *c.CostUSD
		c.CostUSD = &v
	}
	return &c
}

var _ provider.Provider = (*Fake)(nil)
