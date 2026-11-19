package claude

import (
	"context"
	"errors"
	"sync"
	"time"
)

// A new session's id is known only once its child reports system/init, which the CLI sends
// after it has read the first user frame. Until then the child belongs to no session: it is
// not in procs, nothing it says is announced, and it is killed if init does not come.
const (
	// defaultInitWait bounds the wait for init. It stays below the Service's 30 s budget for a
	// provider call, so a slow child fails here, with its own error, and not on that budget.
	defaultInitWait = 20 * time.Second
	// maxEarly is how many lifecycle messages (a permission request, its withdrawal, a result)
	// may come before init; more than that is a child that misbehaves.
	maxEarly = 256
)

var (
	errNoInit          = errors.New("the Claude process did not report a session id in time")
	errEndedBeforeInit = errors.New("the Claude process ended before reporting a session id")
	errBadInit         = errors.New("the Claude process reported an unusable session id")
)

// CreateSession starts a child in dir with no --resume, inside the same process tree as every
// child, writes prompt as its first user frame and waits, at most initWait and while ctx
// lasts, for system/init. Its session id (a UUID) names the session from then on: the child
// is registered like a resumed one with the prompt's turn counted (busy), and the lifecycle
// messages it sent before init, such as a permission request, are handled first, under that
// id. Anything else fails cleanly: the child is killed and waited for, nothing is announced,
// and the error is fixed text (never the prompt, the folder or the child's output).
func (a *Adapter) CreateSession(ctx context.Context, dir, prompt string) (string, error) {
	a.mu.Lock()
	err := a.spawnableLocked()
	bin, mode := a.bin, a.mode
	a.mu.Unlock()
	if err != nil {
		return "", err
	}
	s, err := a.newSession(spawnConfig{Bin: bin, Dir: dir, New: true, PermissionMode: mode})
	if err != nil {
		return "", err
	}
	if err := s.sendUser(ctx, prompt); err != nil {
		discard(s)
		return "", errUnreachable
	}
	sid, early, err := a.awaitInit(ctx, s)
	if err != nil {
		discard(s)
		return "", err
	}
	a.mu.Lock()
	if a.closing || a.procs[sid] != nil {
		a.mu.Unlock()
		discard(s)
		if a.closing {
			return "", errClosing
		}
		return "", errBadInit // an id that is already running is not a new session
	}
	p := &proc{sid: sid, s: prime(s, early), gone: make(chan struct{}), turns: 1}
	a.procs[sid] = p
	delete(a.errs, sid)
	a.emit(status(sid, "busy"))
	a.mu.Unlock()
	go a.read(p)
	return sid, nil
}

// awaitInit reads s until system/init and returns its session id with the lifecycle messages
// read before it, in order. Other kinds before init (assistant text, hooks) are dropped, as
// read would drop them.
func (a *Adapter) awaitInit(ctx context.Context, s ccSession) (string, []Message, error) {
	expired := make(chan struct{})
	var once sync.Once
	t := a.afterFunc(a.initWait, func() { once.Do(func() { close(expired) }) })
	defer t.Stop()
	var early []Message
	for {
		select {
		case m, ok := <-s.recv():
			switch {
			case !ok:
				return "", nil, errEndedBeforeInit
			case m.Kind == KindSystemInit:
				if !uuidRe.MatchString(m.SessionID) {
					return "", nil, errBadInit
				}
				return m.SessionID, early, nil
			case m.Kind == KindResult || m.Kind == KindControlRequest || m.Kind == KindControlCancel:
				if len(early) == maxEarly {
					return "", nil, errBadInit
				}
				early = append(early, m)
			}
		case <-expired:
			return "", nil, errNoInit
		case <-ctx.Done():
			return "", nil, errNoInit
		case <-a.down:
			return "", nil, errClosing
		}
	}
}

// discard kills a child that never became a session and waits for it.
func discard(s ccSession) {
	s.kill()
	s.wait()
}

// primed is a child whose first messages were read before it was registered: recv yields
// them again, then everything the child says after them.
type primed struct {
	ccSession
	ch chan Message
}

func prime(s ccSession, early []Message) *primed {
	p := &primed{ccSession: s, ch: make(chan Message)}
	go func() {
		defer close(p.ch)
		for _, m := range early {
			p.ch <- m
		}
		for m := range s.recv() {
			p.ch <- m
		}
	}()
	return p
}

func (p *primed) recv() <-chan Message { return p.ch }
