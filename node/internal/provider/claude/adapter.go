package claude

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"sync"
	"time"

	"tsukuru/node/internal/provider"
)

// Errors and events carry fixed text and a result subtype only: never stderr,
// env, prompt or tool output.
var (
	errNotConnected     = errors.New("the Claude provider is not connected")
	errClosing          = errors.New("the Claude provider is shutting down")
	errAlreadyConnected = errors.New("the Claude provider is already connected")
	// errUnreachable: the child's pipe was dead, and so was the respawned one.
	errUnreachable = errors.New("the Claude process could not be reached")
	// errSubtype is the only shape of subtype that may become an error name (it
	// comes off the wire); anything else is ClaudeError.
	errSubtype = regexp.MustCompile(`^error[a-z0-9_]{0,60}$`)
)

const (
	runErrorName    = "ClaudeError"
	runErrorMessage = "the Claude run ended with an error"
	exitedName      = "ProcessExited"
	floodMessage    = "the Claude process was stopped for producing too many events"
)

// ccSession is one running child (stdioSession; tests inject scripted ones).
type ccSession interface {
	sendUser(ctx context.Context, text string) error
	// answer writes the control response to one can_use_tool request.
	answer(ctx context.Context, requestID string, d decision) error
	// interrupt asks the CLI to stop the turn in flight; the process survives it.
	interrupt(ctx context.Context) error
	closeInput()
	kill()
	recv() <-chan Message
	wait() int
}

// Config is what the Node passes to New.
type Config struct {
	PermissionMode string        // "", "default" or "acceptEdits" (validated by buildArgv)
	IdleReap       time.Duration // idle time before a child is reaped; 0 means defaultIdleReap
	AbortGrace     time.Duration // wait for an interrupted turn before the tree is killed; 0 means defaultAbortGrace
	LateWait       time.Duration // wait for the result of a turn a late answer reopened (late.go); 0 means defaultLateWait
}

// Lifecycle timings. The idle default and the exit grace were measured live
// (L7, L11): the CLI needs up to 4.6 s to leave after its stdin closes.
const (
	defaultIdleReap = 300 * time.Second
	exitGrace       = 5 * time.Second // after the stdin close, before the kill
	shutdownGrace   = 2 * time.Second // the same, when the Node is stopping
)

// stopper is what a started timer offers (a *time.Timer; tests inject fakes).
type stopper interface{ Stop() bool }

type proc struct {
	sid   string
	s     ccSession
	turns int     // prompts written whose result has not arrived
	asks  []*perm // permissions awaiting a reply, oldest first

	retiring bool          // no new prompt may use it; it is being ended or waited for
	gone     chan struct{} // closed once the child has been waited for and forgotten
	gen      uint64        // bumped on every arm/disarm: a stale timer callback is a no-op
	reap     stopper       // idle timer
	grace    stopper       // kill-after-grace timer

	aborting bool    // an interrupt was sent; the turn's end is expected (see abort.go)
	abortGen uint64  // bumped when the abort ends: a stale watchdog callback is a no-op
	watchdog stopper // kills the tree when the interrupted result does not come

	late    stopper // set while a turn reopened by a late answer waits for its result (late.go)
	lateGen uint64  // bumped when that turn ends: a stale bound callback is a no-op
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

	// Timing, replaced by tests so that none of them waits for real time.
	idleReap      time.Duration
	exitGrace     time.Duration
	shutdownGrace time.Duration
	abortGrace    time.Duration
	lateWait      time.Duration
	initWait      time.Duration // how long a new session's child may take to report its id (create.go)
	afterFunc     func(time.Duration, func()) stopper

	down     chan struct{} // closed when shutdown begins: a child still waiting for init is ended
	downOnce sync.Once

	pump *pump
	scan *sessionScan // lists the on-disk transcripts (sessions.go)

	mu      sync.Mutex // guards what follows; nothing sends on the event channel under it
	bin     string     // resolved by Connect
	closing bool       // shutdown began: nothing is spawned any more
	// procs holds at most one child per session, live or retiring: a retiring
	// child stays here until it was waited for, and a new prompt waits for that.
	procs map[string]*proc
	errs  map[string]json.RawMessage // newest finished run's error, until the session is busy again
	perms map[string]*perm           // pending permissions by minted id; only live children's
}

// New returns an adapter that is inert until Connect.
func New(cfg Config) *Adapter {
	idle := cfg.IdleReap
	if idle <= 0 {
		idle = defaultIdleReap
	}
	abort := cfg.AbortGrace
	if abort <= 0 {
		abort = defaultAbortGrace
	}
	late := cfg.LateWait
	if late <= 0 {
		late = defaultLateWait
	}
	a := &Adapter{
		mode: cfg.PermissionMode, getenv: os.Getenv, lookPath: exec.LookPath,
		newSession: newStdio, pump: newPump(), scan: newSessionScan(os.Getenv),
		idleReap: idle, exitGrace: exitGrace, shutdownGrace: shutdownGrace, abortGrace: abort, lateWait: late,
		initWait: defaultInitWait, afterFunc: realAfterFunc, down: make(chan struct{}),
		procs: map[string]*proc{}, errs: map[string]json.RawMessage{}, perms: map[string]*perm{},
	}
	// A session may start only where its transcript says it lives (sessions.go).
	a.locate = func(ctx context.Context, sid string) (string, error) { return a.scan.locate(ctx, sid) }
	return a
}

func realAfterFunc(d time.Duration, f func()) stopper { return time.AfterFunc(d, f) }

func newStdio(cfg spawnConfig) (ccSession, error) {
	s, err := newStdioSession(cfg)
	if err != nil {
		return nil, err // not s: a nil *stdioSession in the interface is non-nil
	}
	return s, nil
}

// Capabilities are constant: a new session can be started (create.go), permissions die
// with the child, transcripts are on disk, and a prompt sent to a busy child is queued
// (live check L6).
func (a *Adapter) Capabilities() provider.Capabilities {
	return provider.Capabilities{StartSession: true, Transcripts: true, QueuedPrompts: true, Usage: true}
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

// start begins event delivery. When ctx is done the pump stops (what it still
// holds is dropped), every child is ended and waited for, and only then does
// the channel close: no child outlives it.
func (a *Adapter) start(ctx context.Context) <-chan provider.Event {
	out := make(chan provider.Event)
	go func() {
		a.pump.run(ctx, out)
		a.shutdown()
		close(out)
	}()
	return out
}

// shutdown ends every child: stdin closed, killed after the shutdown grace,
// then waited for. Nothing is spawned once it has begun.
func (a *Adapter) shutdown() {
	a.downOnce.Do(func() { close(a.down) })
	a.mu.Lock()
	a.closing = true
	all := make([]*proc, 0, len(a.procs))
	for _, p := range a.procs {
		p.retiring = true
		a.disarmLocked(p)
		all = append(all, p)
	}
	a.mu.Unlock()
	for _, p := range all {
		p.s.closeInput()
		t := a.afterFunc(a.shutdownGrace, p.s.kill)
		defer t.Stop()
	}
	for _, p := range all {
		<-p.gone
	}
}

// endGracefully closes p's stdin and kills it if it is still there when the
// grace ends. A child that leaves by itself keeps its real exit code.
func (a *Adapter) endGracefully(p *proc, grace time.Duration) {
	p.s.closeInput()
	a.mu.Lock()
	defer a.mu.Unlock()
	a.killAfterLocked(p, grace)
}

// killAfterLocked kills p when the grace runs out, unless it is gone by then.
func (a *Adapter) killAfterLocked(p *proc, grace time.Duration) {
	t := a.afterFunc(grace, p.s.kill)
	select {
	case <-p.gone:
		t.Stop()
	default:
		p.grace = t
	}
}

// armLocked starts the idle timer when nothing is in flight; disarmLocked stops
// it. A callback of a timer that was replaced or stopped finds a newer
// generation and does nothing.
func (a *Adapter) armLocked(p *proc) {
	a.disarmLocked(p)
	if p.turns > 0 || len(p.asks) > 0 || p.retiring || a.closing {
		return
	}
	gen := p.gen
	p.reap = a.afterFunc(a.idleReap, func() { a.reapIdle(p, gen) })
}

func (a *Adapter) disarmLocked(p *proc) {
	p.gen++
	if p.reap != nil {
		p.reap.Stop()
		p.reap = nil
	}
}

// reapIdle ends a child that stayed idle for the whole interval. It never
// reaps a child with a run in flight (closing stdin does not abort a turn, live
// check L7) or a permission waiting for its answer.
func (a *Adapter) reapIdle(p *proc, gen uint64) {
	a.mu.Lock()
	if p.gen != gen || p.retiring || p.turns > 0 || len(p.asks) > 0 || a.closing {
		a.mu.Unlock()
		return
	}
	p.retiring = true
	p.reap = nil
	a.mu.Unlock()
	a.endGracefully(p, a.exitGrace)
}

// SendPrompt writes the text to the session's child (spawning it if needed) and
// returns once the pipe accepted it, not when the run ends; a busy child queues it.
//
// A write that finds the pipe closed (the child ended) retires that child and
// respawns once; a second dead pipe returns errUnreachable.
func (a *Adapter) SendPrompt(ctx context.Context, sessionID, text string) error {
	for attempt := 0; ; attempt++ {
		p, err := a.claim(ctx, sessionID)
		if err != nil {
			return err
		}
		err = p.s.sendUser(ctx, text)
		if err == nil {
			return nil
		}
		dead := errors.Is(err, errPipeClosed)
		a.abandon(p, dead)
		switch {
		case !dead:
			return err
		case attempt == 1:
			return errUnreachable
		}
	}
}

// abandon takes back the prompt whose write failed. A dead child is also retired;
// prompts queued behind it end like in a crash.
func (a *Adapter) abandon(p *proc, dead bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if p.turns > 0 {
		if p.turns--; p.turns == 0 {
			a.emit(status(p.sid, "idle"))
			a.armLocked(p)
		}
	}
	if dead {
		a.retireLocked(p, errUnreachable.Error())
	}
}

// retireLocked kills p, unless it is already being ended. p stays in procs until
// it was waited for (see claim). Prompts still in flight end with a
// ProcessExited error and idle.
func (a *Adapter) retireLocked(p *proc, message string) {
	if a.procs[p.sid] != p || p.retiring {
		return
	}
	p.retiring = true
	a.disarmLocked(p)
	p.s.kill()
	a.dropAllLocked(p)
	a.endTurnsLocked(p, message)
}

// endTurnsLocked closes every run still in flight as a ProcessExited failure.
func (a *Adapter) endTurnsLocked(p *proc, message string) {
	a.endLateLocked(p)
	if p.turns == 0 {
		return
	}
	p.turns = 0
	raw := errorRaw(exitedName, message)
	a.errs[p.sid] = raw
	a.emit(provider.Event{Type: provider.SessionError, SessionID: p.sid, Raw: raw})
	a.emit(status(p.sid, "idle"))
}

// claim returns the child of sid with one more prompt counted against it. There
// is at most one child per session: while the previous one is retiring (reaped,
// retired or ended) the prompt waits until it was waited for, then spawns the
// next. The prompt is counted and busy announced before the write, so a fast
// result can never overtake it; a failed write takes both back (abandon).
//
// The directory of an unknown child is looked up on disk with a.mu released, so
// a slow disk delays only the prompt that waits for it. The child is spawned only
// after the lock is taken again and the session is checked once more: of two
// prompts that looked the same session up, one spawns and the other reuses it.
func (a *Adapter) claim(ctx context.Context, sid string) (*proc, error) {
	var dir string
	located := false
	for {
		a.mu.Lock()
		p := a.procs[sid]
		if p != nil && (p.retiring || p.aborting) { // an aborting child always ends: see abort.go
			gone := p.gone
			a.mu.Unlock()
			select {
			case <-gone:
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		if p == nil {
			if err := a.spawnableLocked(); err != nil {
				a.mu.Unlock()
				return nil, err
			}
			if !located {
				a.mu.Unlock()
				var err error
				if dir, err = a.locate(ctx, sid); err != nil {
					return nil, err
				}
				located = true
				continue
			}
			var err error
			if p, err = a.spawnLocked(sid, dir); err != nil {
				a.mu.Unlock()
				return nil, err
			}
		}
		a.disarmLocked(p)
		if p.late != nil {
			// A turn reopened by a late answer is taken over: this prompt's result
			// ends it, so it is not counted twice and the session is already busy.
			a.endLateLocked(p)
		} else if p.turns++; p.turns == 1 {
			delete(a.errs, sid)
			a.emit(status(sid, "busy"))
		}
		a.mu.Unlock()
		return p, nil
	}
}

// spawnableLocked refuses a spawn before any lookup when the adapter is not
// connected or is shutting down.
func (a *Adapter) spawnableLocked() error {
	if a.closing {
		return errClosing
	}
	if a.bin == "" {
		return errNotConnected
	}
	return nil
}

// spawnLocked starts the child of a located session in dir. The spawn runs under
// a.mu, which is what keeps it single; a.procs[sid] is empty here by construction.
func (a *Adapter) spawnLocked(sid, dir string) (*proc, error) {
	if err := a.spawnableLocked(); err != nil {
		return nil, err
	}
	s, err := a.newSession(spawnConfig{Bin: a.bin, Dir: dir, SessionID: sid, PermissionMode: a.mode})
	if err != nil {
		return nil, err
	}
	p := &proc{sid: sid, s: s, gone: make(chan struct{})}
	a.procs[sid] = p
	go a.read(p)
	return p, nil
}

// read maps the child's output until its stdout ends, then waits for the child
// and forgets it; a child that ends mid-turn fails its runs. Only results are
// lifecycle: assistant, user and stream_event never enter the queue, a repeated
// system/init is a turn header, never a new process, and a retiring child's
// output is dropped. Permission requests and their withdrawals are lifecycle too.
//
// A stdout that ends with the process still alive is not a reason to kill it at
// once (that would hide its real exit code): it is ended like a reaped child,
// stdin closed and killed only after the grace. Its pending permissions are
// dropped (replied) before its failed runs are closed.
func (a *Adapter) read(p *proc) {
	for m := range p.s.recv() {
		switch m.Kind {
		case KindResult, KindControlRequest, KindControlCancel:
			deny := ""
			a.mu.Lock()
			if a.procs[p.sid] == p && !p.retiring {
				switch m.Kind {
				case KindResult:
					a.finishLocked(p, m)
				case KindControlRequest:
					deny = a.askLocked(p, m)
				default:
					a.cancelLocked(p, m.RequestID)
				}
			}
			a.mu.Unlock()
			if deny != "" {
				a.denyUnreadable(p, deny) // outside the lock: the write may wait
			}
		}
	}
	a.mu.Lock()
	first := !p.retiring
	p.retiring = true
	a.disarmLocked(p)
	a.dropAllLocked(p)
	a.mu.Unlock()
	if first {
		a.endGracefully(p, a.exitGrace)
	}
	code := p.s.wait()
	a.mu.Lock()
	defer a.mu.Unlock()
	if p.grace != nil {
		p.grace.Stop()
	}
	if a.procs[p.sid] == p {
		delete(a.procs, p.sid)
	}
	a.endTurnsLocked(p, "the Claude process ended (exit code "+strconv.Itoa(code)+")")
	close(p.gone)
}

// finishLocked ends one run. Every queued prompt has its own result; the session
// is idle only when the last one has arrived. The outcome is decided by is_error
// and the error_* subtype, never by "success" alone.
func (a *Adapter) finishLocked(p *proc, m Message) {
	if p.turns == 0 {
		return // a result nobody asked for
	}
	if p.aborting { // the interrupt was sent: this result ends the aborted run
		a.abortedLocked(p, true)
		return
	}
	if a.pump.size() >= maxQueuedEvents { // the consumer is stalled and this child floods
		a.retireLocked(p, floodMessage)
		return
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
		a.endLateLocked(p)
		a.emit(status(p.sid, "idle"))
		a.armLocked(p)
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
	return errorRaw(name, runErrorMessage)
}

func errorRaw(name, message string) json.RawMessage {
	raw, _ := json.Marshal(map[string]any{"error": map[string]any{
		"name": name, "data": map[string]string{"message": message}}})
	return raw
}

// SessionStatusMap reports "busy" for sessions with a prompt in flight or a
// permission waiting for its answer; idle sessions are absent.
func (a *Adapter) SessionStatusMap(context.Context) (map[string]string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	m := map[string]string{}
	for sid, p := range a.procs {
		if p.turns > 0 || len(p.asks) > 0 {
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

// Sessions lists the newest transcripts on disk (see sessions.go).
func (a *Adapter) Sessions(ctx context.Context) ([]provider.Session, error) {
	return a.scan.list(ctx)
}

// Messages maps a session's transcript to messages (see messages.go).
func (a *Adapter) Messages(ctx context.Context, sid string, limit int) ([]provider.Message, error) {
	return a.scan.messages(ctx, sid, limit)
}

// Usage reports a session's usage from its transcript (see usage.go).
func (a *Adapter) Usage(ctx context.Context, sid string) (*provider.Usage, error) {
	return a.scan.usage(ctx, sid)
}

var _ provider.Provider = (*Adapter)(nil)
