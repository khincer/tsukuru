package claude

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"regexp"
	"sync"

	"tsukuru/node/internal/provider"
)

// Errors and events carry fixed text and a result subtype only: never stderr,
// env, prompt or tool output.
var (
	errNotConnected     = errors.New("the Claude provider is not connected")
	errAlreadyConnected = errors.New("the Claude provider is already connected")
	// errSubtype is the only shape of subtype that may become an error name (it
	// comes off the wire); anything else is ClaudeError.
	errSubtype = regexp.MustCompile(`^error[a-z0-9_]{0,60}$`)
)

const (
	runErrorName    = "ClaudeError"
	runErrorMessage = "the Claude run ended with an error"
)

// ccSession is one running child (stdioSession; tests inject scripted ones).
type ccSession interface {
	sendUser(ctx context.Context, text string) error
	closeInput()
	kill()
	recv() <-chan Message
	wait() int
}

// Config is what the Node passes to New.
type Config struct {
	PermissionMode string // "", "default" or "acceptEdits" (validated by buildArgv)
}

type proc struct {
	sid   string
	s     ccSession
	turns int // prompts written whose result has not arrived
}

// Adapter drives one Claude Code child per active session and delivers their
// lifecycle as provider events. Permissions, abort, reaping, sessions and
// messages arrive in later slices; their methods are inert until then.
type Adapter struct {
	mode string

	// Seams, replaced by tests.
	getenv     func(string) string
	lookPath   func(string) (string, error)
	locate     func(ctx context.Context, sid string) (dir string, err error)
	newSession func(spawnConfig) (ccSession, error)

	pump *pump

	mu    sync.Mutex // guards what follows; nothing sends on the event channel under it
	bin   string     // resolved by Connect
	procs map[string]*proc
	errs  map[string]json.RawMessage // newest finished run's error, until the session is busy again
}

// New returns an adapter that is inert until Connect.
func New(cfg Config) *Adapter {
	return &Adapter{
		mode: cfg.PermissionMode, getenv: os.Getenv, lookPath: exec.LookPath,
		locate: defaultLocate, newSession: newStdio, pump: newPump(),
		procs: map[string]*proc{}, errs: map[string]json.RawMessage{},
	}
}

// defaultLocate knows no session: the Sessions scan is wired in a later slice.
func defaultLocate(context.Context, string) (string, error) { return "", provider.ErrSessionNotFound }

func newStdio(cfg spawnConfig) (ccSession, error) {
	s, err := newStdioSession(cfg)
	if err != nil {
		return nil, err // not s: a nil *stdioSession in the interface is non-nil
	}
	return s, nil
}

// Capabilities are constant: permissions die with the child, transcripts are on
// disk, and a prompt sent to a busy child is queued (live check L6).
func (a *Adapter) Capabilities() provider.Capabilities {
	return provider.Capabilities{Transcripts: true, QueuedPrompts: true}
}

// Connect resolves the binary (refusing a .cmd/.bat shim) and gates its version
// before anything is spawned. A refusal returns no channel.
func (a *Adapter) Connect(ctx context.Context) (<-chan provider.Event, error) {
	bin, err := resolveBin(a.getenv, a.lookPath)
	if err != nil {
		return nil, err
	}
	if err := checkVersion(ctx, bin); err != nil {
		return nil, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.bin != "" {
		return nil, errAlreadyConnected
	}
	a.bin = bin
	return a.start(ctx), nil
}

// start begins event delivery; the channel closes when ctx is done.
func (a *Adapter) start(ctx context.Context) <-chan provider.Event {
	out := make(chan provider.Event)
	go a.pump.run(ctx, out)
	return out
}

// SendPrompt writes the text to the session's child (spawning it if needed) and
// returns once the pipe accepted it, not when the run ends; a busy child queues it.
func (a *Adapter) SendPrompt(ctx context.Context, sessionID, text string) error {
	a.mu.Lock()
	p, err := a.procLocked(ctx, sessionID)
	if err != nil {
		a.mu.Unlock()
		return err
	}
	// Count the prompt and announce busy before the write, so a fast result can
	// never overtake it. A failed write takes both back below.
	if p.turns++; p.turns == 1 {
		delete(a.errs, sessionID)
		a.emit(status(sessionID, "busy"))
	}
	a.mu.Unlock()

	if err := p.s.sendUser(ctx, text); err != nil {
		a.mu.Lock()
		if p.turns > 0 {
			if p.turns--; p.turns == 0 {
				a.emit(status(sessionID, "idle"))
			}
		}
		a.mu.Unlock()
		return err
	}
	return nil
}

// procLocked returns the live child of sid, spawning one for a known session.
// The spawn runs under a.mu; a later slice narrows that with a spawn guard.
func (a *Adapter) procLocked(ctx context.Context, sid string) (*proc, error) {
	if p := a.procs[sid]; p != nil {
		return p, nil
	}
	if a.bin == "" {
		return nil, errNotConnected
	}
	dir, err := a.locate(ctx, sid)
	if err != nil {
		return nil, err
	}
	s, err := a.newSession(spawnConfig{Bin: a.bin, Dir: dir, SessionID: sid, PermissionMode: a.mode})
	if err != nil {
		return nil, err
	}
	p := &proc{sid: sid, s: s}
	a.procs[sid] = p
	go a.read(p)
	return p, nil
}

// read maps the child's output until its stdout ends, then forgets the child
// (events for a child that ends mid-turn arrive with the failure slice). Only
// results are lifecycle: assistant, user and stream_event never enter the queue,
// and a repeated system/init is a turn header, never a new process.
func (a *Adapter) read(p *proc) {
	for m := range p.s.recv() {
		if m.Kind == KindResult {
			a.mu.Lock()
			a.finishLocked(p, m)
			a.mu.Unlock()
		}
	}
	p.s.wait()
	a.mu.Lock()
	if a.procs[p.sid] == p {
		delete(a.procs, p.sid)
	}
	a.mu.Unlock()
}

// finishLocked ends one run. Every queued prompt has its own result; the session
// is idle only when the last one has arrived. The outcome is decided by is_error
// and the error_* subtype, never by "success" alone.
func (a *Adapter) finishLocked(p *proc, m Message) {
	if p.turns == 0 {
		return // a result nobody asked for
	}
	p.turns--
	if m.Failed() {
		raw := runError(m)
		a.errs[p.sid] = raw
		a.emit(provider.Event{Type: provider.SessionError, SessionID: p.sid, Raw: raw})
	} else {
		delete(a.errs, p.sid)
	}
	if p.turns == 0 {
		a.emit(status(p.sid, "idle"))
	}
}

func (a *Adapter) emit(ev provider.Event) { a.pump.emit(ev) }

func status(sid, typ string) provider.Event {
	raw, _ := json.Marshal(map[string]any{"status": map[string]string{"type": typ}})
	return provider.Event{Type: provider.SessionStatus, SessionID: sid, Raw: raw}
}

// runError builds the session.error Raw of a failed result from its subtype and
// fixed text only.
func runError(m Message) json.RawMessage {
	name := runErrorName
	if errSubtype.MatchString(m.Subtype) {
		name = m.Subtype
	}
	raw, _ := json.Marshal(map[string]any{"error": map[string]any{
		"name": name, "data": map[string]string{"message": runErrorMessage}}})
	return raw
}

// SessionStatusMap reports "busy" for sessions with a prompt in flight; idle
// sessions are absent.
func (a *Adapter) SessionStatusMap(context.Context) (map[string]string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	m := map[string]string{}
	for sid, p := range a.procs {
		if p.turns > 0 {
			m[sid] = "busy"
		}
	}
	return m, nil
}

// SessionErrors reports, for the queried sessions, the error of the newest
// finished run until the session goes busy again.
func (a *Adapter) SessionErrors(_ context.Context, ids []string) (map[string]json.RawMessage, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	m := map[string]json.RawMessage{}
	for _, id := range ids {
		if raw, ok := a.errs[id]; ok {
			m[id] = raw
		}
	}
	return m, nil
}

// Inert until their slices land.

func (a *Adapter) ReplyPermission(context.Context, string, string, provider.Reply) error {
	return provider.ErrAlreadyResolved
}
func (a *Adapter) Abort(context.Context, string) error                     { return nil }
func (a *Adapter) Sessions(context.Context) ([]provider.Session, error)    { return nil, nil }
func (a *Adapter) UnresolvedPermissions(context.Context) ([]string, error) { return []string{}, nil }
func (a *Adapter) Messages(context.Context, string, int) ([]provider.Message, error) {
	return nil, provider.ErrSessionNotFound
}

var _ provider.Provider = (*Adapter)(nil)
