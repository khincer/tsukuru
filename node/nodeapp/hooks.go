package nodeapp

import (
	"context"
	"log/slog"
	"sync"

	"tsukuru/node/internal/commands"
	"tsukuru/node/internal/config"
	"tsukuru/node/internal/events"
	"tsukuru/node/internal/push"
)

// expoBaseURL is where pushes go; only a test replaces it, never an environment variable.
var expoBaseURL = push.DefaultBaseURL

// fanout joins Service hooks, skipping nil ones; each is a queue push, which never blocks.
func fanout(hooks ...func(commands.ApprovalEvent)) func(commands.ApprovalEvent) {
	var live []func(commands.ApprovalEvent)
	for _, h := range hooks {
		if h != nil {
			live = append(live, h)
		}
	}
	switch len(live) {
	case 0:
		return nil
	case 1:
		return live[0]
	}
	return func(e commands.ApprovalEvent) {
		for _, h := range live {
			h(e)
		}
	}
}

// startPush returns the Service hook that pushes approvals to registered phones, on its own
// queue so an embedder hook never delays it. Inert until a device registers a token.
func startPush(ctx context.Context, st *events.Store, log *slog.Logger) func(commands.ApprovalEvent) {
	client := &push.Client{BaseURL: expoBaseURL, AccessToken: config.ExpoAccessToken(), Logger: log}
	svc := &push.Service{Store: st, Client: client, Log: log, Ctx: ctx}
	pol := &push.Policy{Deliver: svc.Notify}
	context.AfterFunc(ctx, pol.Stop)
	return startApprovalQueue(ctx, pol.Asked, pol.Resolved)
}

// approvalQueue hands the Service's approval events to the embedder's hooks without ever
// making the Service wait. push (called under Service.mu) appends to an unbounded slice and
// wakes one goroutine, which calls the hooks in order, so a slow hook delays later hooks only
// and nothing is dropped or reordered. A hook that panics is contained: the value is never
// logged, because it may be built from anything.
type approvalQueue struct {
	asked, resolved func(sessionID, permissionID string)
	mu              sync.Mutex
	q               []commands.ApprovalEvent
	wake            chan struct{} // capacity 1: a pending wake already covers every queued event
}

// startApprovalQueue returns the Service hook for the two embedder hooks, or nil when both are
// nil (the Service then pays one nil check). The goroutine ends with ctx.
func startApprovalQueue(ctx context.Context, asked, resolved func(sessionID, permissionID string)) func(commands.ApprovalEvent) {
	if asked == nil && resolved == nil {
		return nil
	}
	q := &approvalQueue{asked: asked, resolved: resolved, wake: make(chan struct{}, 1)}
	go q.run(ctx)
	return q.push
}

func (q *approvalQueue) push(e commands.ApprovalEvent) {
	q.mu.Lock()
	q.q = append(q.q, e)
	q.mu.Unlock()
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

func (q *approvalQueue) run(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-q.wake:
		}
		for {
			q.mu.Lock()
			if len(q.q) == 0 {
				q.mu.Unlock()
				break
			}
			e := q.q[0]
			q.q[0] = commands.ApprovalEvent{}
			q.q = q.q[1:]
			q.mu.Unlock()
			if ctx.Err() != nil {
				return
			}
			q.deliver(e)
		}
	}
}

func (q *approvalQueue) deliver(e commands.ApprovalEvent) {
	defer func() { _ = recover() }() // the value is dropped on purpose, see approvalQueue
	hook := q.resolved
	if e.Asked {
		hook = q.asked
	}
	if hook != nil {
		hook(e.SessionID, e.PermissionID)
	}
}
