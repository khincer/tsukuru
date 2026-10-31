package claude

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"time"

	"tsukuru/node/internal/provider"
)

const (
	abortedName    = "MessageAbortedError"
	abortedMessage = "Aborted"
	// abortMessage is the fixed text of a denial caused by an abort.
	abortMessage = "Aborted in Tsukuru"

	// defaultAbortGrace is how long an interrupt may go unanswered before the tree
	// is killed; abortKillGrace is the wait between the stdin close and the kill
	// once the interrupted result has arrived.
	defaultAbortGrace = 5 * time.Second
	abortKillGrace    = 2 * time.Second
)

// Abort stops the turn in flight. With a live busy child it denies every pending
// permission with interrupt:true (replied is emitted for each), writes a control
// interrupt and returns at once: it never waits for the turn to end, so it works
// with the event channel undrained. The turn then ends in one of three ways, each
// emitting MessageAbortedError and idle and retiring the child (which kills the
// tool descendants an interrupt would leave alive, live check L13):
//   - the next result arrives (finishLocked);
//   - the watchdog finds no result within the abort grace and kills the tree;
//   - the interrupt could not be written, and the tree is killed at once.
//
// A session without a live child, an idle one, or one already aborting is a no-op.
func (a *Adapter) Abort(ctx context.Context, sessionID string) error {
	a.mu.Lock()
	p := a.procs[sessionID]
	if p == nil || p.retiring || p.aborting || p.turns == 0 && len(p.asks) == 0 {
		a.mu.Unlock()
		return nil
	}
	p.aborting = true
	// An ask whose reply is being written is left to that reply: a second answer
	// for the same request would be a duplicate frame.
	asks := slices.DeleteFunc(slices.Clone(p.asks), func(pm *perm) bool { return pm.answering })
	for _, pm := range asks {
		pm.answering = true // a racing reply must not write a second answer
	}
	a.mu.Unlock()

	for _, pm := range asks { // write errors are tolerated: the ask goes either way
		_ = p.s.answer(ctx, pm.requestID, decision{interrupt: true})
	}
	err := p.s.interrupt(ctx)

	a.mu.Lock()
	defer a.mu.Unlock()
	for _, pm := range asks {
		a.dropLocked(pm)
	}
	switch {
	case !p.aborting || p.retiring: // the turn ended while the frames were written
	case err != nil:
		a.abortedLocked(p, false)
	default:
		gen := p.abortGen
		p.watchdog = a.afterFunc(a.abortGrace, func() { a.abortExpired(p, gen) })
	}
	return nil
}

// abortExpired is the watchdog: the interrupted result did not come in time.
func (a *Adapter) abortExpired(p *proc, gen uint64) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if p.abortGen == gen && p.aborting && !p.retiring {
		a.abortedLocked(p, false)
	}
}

// abortedLocked ends an aborted run: its permissions are dropped, the prompts queued
// behind it are forgotten, MessageAbortedError and idle are emitted, and the child
// is retired. Graceful closes its stdin and kills it after abortKillGrace; otherwise
// the tree is killed at once. The retired child stays in procs until it was waited
// for, so a prompt that follows respawns exactly one child (see claim).
func (a *Adapter) abortedLocked(p *proc, graceful bool) {
	p.aborting = false
	p.abortGen++
	if p.watchdog != nil {
		p.watchdog.Stop()
		p.watchdog = nil
	}
	p.retiring = true
	a.disarmLocked(p)
	a.endLateLocked(p)
	a.dropAllLocked(p)
	p.turns = 0
	raw := errorRaw(abortedName, abortedMessage)
	a.errs[p.sid] = raw
	a.emit(provider.Event{Type: provider.SessionError, SessionID: p.sid, Raw: raw})
	a.emit(status(p.sid, "idle"))
	if graceful {
		p.s.closeInput()
		a.killAfterLocked(p, abortKillGrace)
		return
	}
	p.s.kill()
}

// interrupt writes a control interrupt on the same pipe as the prompts.
func (s *stdioSession) interrupt(ctx context.Context) error {
	b, err := json.Marshal(map[string]any{
		"type":       "control_request",
		"request_id": "tsk_" + strconv.FormatUint(s.interrupts.Add(1), 10),
		"request":    map[string]string{"subtype": "interrupt"},
	})
	if err != nil {
		return errPipeClosed // unreachable for these values; keep the text fixed
	}
	return s.w.send(ctx, append(b, '\n'))
}
