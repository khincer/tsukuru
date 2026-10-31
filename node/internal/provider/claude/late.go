package claude

import "tsukuru/node/internal/provider"

// A run's result can arrive while one of its permissions is still waiting for
// the human (the turn already ended: turns is 0). The answer then lets the child
// work again, so it reopens the turn: busy is emitted and one turn is counted.
// The child's next result ends it the normal way (idle, or session.error then
// idle). If no result comes within the late wait, the turn ends with a fixed
// error and idle, so the session never stays busy and the reply command fails
// instead of being completed by an unrelated later turn.
//
// A prompt sent while the reopened turn waits takes it over (claim): its result
// ends it. An abort ends it like any other turn.

// defaultLateWait is as long as an idle child is kept (defaultIdleReap): a
// reopened turn may wait as long as the Node would keep an idle child alive, and
// a tool the answer allowed (a build, a test run) gets the same five minutes to
// report before the run is given up.
const defaultLateWait = defaultIdleReap

// lateMessage is the fixed text of a reopened turn that never reported its end.
const lateMessage = "the Claude run did not report its end after the permission answer"

// reopenLocked reopens p's ended turn for a late answer. It reports whether it
// did; a turn still open, an abort in progress or a retiring child is left alone.
func (a *Adapter) reopenLocked(p *proc) bool {
	if p.turns > 0 || p.aborting || p.retiring || a.closing {
		return false
	}
	a.disarmLocked(p)
	p.turns = 1
	delete(a.errs, p.sid)
	a.emit(status(p.sid, "busy"))
	gen := p.lateGen
	p.late = a.afterFunc(a.lateWait, func() { a.lateExpired(p, gen) })
	return true
}

// endLateLocked stops the late wait, if one runs; the turn's end is handled by
// the caller.
func (a *Adapter) endLateLocked(p *proc) {
	p.lateGen++
	if p.late != nil {
		p.late.Stop()
		p.late = nil
	}
}

// undoLateLocked takes back a reopened turn whose answer could not be written:
// the ask is still pending, so the child is not working again.
func (a *Adapter) undoLateLocked(p *proc, gen uint64) {
	if p.late == nil || p.lateGen != gen {
		return // its result, a prompt or an abort ended it meanwhile
	}
	a.endLateLocked(p)
	p.turns = 0
	a.emit(status(p.sid, "idle"))
	a.armLocked(p)
}

// lateExpired is the bound: the reopened turn reported nothing in time.
func (a *Adapter) lateExpired(p *proc, gen uint64) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if p.late == nil || p.lateGen != gen || p.retiring || p.aborting || a.closing {
		return
	}
	a.endLateLocked(p)
	p.turns = 0
	raw := errorRaw(runErrorName, lateMessage)
	a.errs[p.sid] = raw
	a.emit(provider.Event{Type: provider.SessionError, SessionID: p.sid, Raw: raw})
	a.emit(status(p.sid, "idle"))
	a.armLocked(p)
}
