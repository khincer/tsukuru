package claude

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"sort"
	"time"

	"tsukuru/node/internal/provider"
)

// denyMessage is the fixed text of a rejection. Tool input never goes into it.
const denyMessage = "Rejected in Tsukuru"

var (
	// errBadReply refuses any reply other than once|reject ("always" included).
	errBadReply = errors.New("the Claude provider accepts only once or reject")
	// errAnswerFrame is fixed text: the encoder's own error could echo input.
	errAnswerFrame = errors.New("the Claude permission answer could not be encoded")
)

// decision is the answer to one permission request.
type decision struct {
	allow bool
	input json.RawMessage // allow: the original tool input, echoed as updatedInput
	// interrupt marks a denial caused by an abort: the CLI stops the whole turn.
	interrupt bool
}

// perm is one can_use_tool request waiting for its answer. Pending permissions
// live in memory only: they die with the child (PermissionsDurable is false).
type perm struct {
	id        string          // minted ccp_ id: the only id the Service ever sees
	requestID string          // the child's own request id, unique only within that child
	p         *proc           // the child that asked
	input     json.RawMessage // the original input, kept apart from the (capped) Raw
	answering bool            // a write is in flight: a racing reply must not write again
}

// mintID returns ccp_ and 16 random hex digits. It is independent of the native
// ids, which two children can send identically.
func mintID() string {
	var b [8]byte
	_, _ = rand.Read(b[:]) // never fails
	return "ccp_" + hex.EncodeToString(b[:])
}

// answerFrame is the control_response for one request: allow echoes the original
// input as updatedInput; deny carries the fixed message and interrupt:false.
func answerFrame(requestID string, d decision) ([]byte, error) {
	type body struct {
		Behavior     string          `json:"behavior"`
		UpdatedInput json.RawMessage `json:"updatedInput,omitempty"`
		Message      string          `json:"message,omitempty"`
		Interrupt    *bool           `json:"interrupt,omitempty"`
	}
	b := body{Behavior: "deny", Message: denyMessage, Interrupt: &d.interrupt}
	if d.interrupt {
		b.Message = abortMessage
	}
	if d.allow {
		b = body{Behavior: "allow", UpdatedInput: d.input}
	}
	var f struct {
		Type     string `json:"type"`
		Response struct {
			Subtype   string `json:"subtype"`
			RequestID string `json:"request_id"`
			Response  body   `json:"response"`
		} `json:"response"`
	}
	f.Type, f.Response.Subtype, f.Response.RequestID, f.Response.Response = "control_response", "success", requestID, b
	out, err := json.Marshal(f)
	if err != nil {
		return nil, errAnswerFrame
	}
	return out, nil
}

// unanswerableMessage is the fixed text of the failure for a permission request
// that carries no id: nothing can be answered, so the child is retired.
const unanswerableMessage = "the Claude process sent a permission request that cannot be answered"

// denyTimeout bounds the write of a fail-closed denial; a write that does not
// finish retires the child, like any other.
const denyTimeout = 5 * time.Second

// isPermissionRequest reports whether a control_request is, or may be, a request for
// a tool decision: a can_use_tool, or one whose subtype cannot be read at all. A
// readable request of another subtype is not ours to answer.
func isPermissionRequest(m Message) bool {
	sub := m.ControlSubtype()
	return sub == "can_use_tool" || sub == ""
}

// askLocked turns a can_use_tool request into a pending permission and a
// permission.asked event. It fails closed, never silently:
//   - without an id it cannot be answered: the child is retired;
//   - one the normalizer cannot read is denied at once (no card, no event, the tool
//     never runs, the turn continues): the returned id is the one to deny, and the
//     caller writes the denial after releasing the lock;
//   - a repeated id is ignored, its card already exists.
func (a *Adapter) askLocked(p *proc, m Message) (deny string) {
	if !isPermissionRequest(m) {
		return ""
	}
	if m.RequestID == "" {
		a.retireLocked(p, unanswerableMessage)
		return ""
	}
	if p.askFor(m.RequestID) != nil {
		return ""
	}
	if a.pump.size() >= maxQueuedEvents { // the consumer is stalled and this child floods
		a.retireLocked(p, floodMessage)
		return ""
	}
	req, ok := m.CanUseTool()
	if !ok {
		return m.RequestID
	}
	raw, err := normalizeAsk(m.RequestID, m.Request)
	if err != nil {
		return m.RequestID
	}
	pm := &perm{id: mintID(), requestID: m.RequestID, p: p, input: present(req.Input)}
	p.asks = append(p.asks, pm)
	a.perms[pm.id] = pm
	a.emit(provider.Event{Type: provider.PermissionAsked, SessionID: p.sid, PermissionID: pm.id, Raw: raw})
	return ""
}

// denyUnreadable answers a permission request nobody can see with a rejection. The
// write error is dropped: a dead or stuck pipe retires the child by itself.
func (a *Adapter) denyUnreadable(p *proc, requestID string) {
	ctx, cancel := context.WithTimeout(context.Background(), denyTimeout)
	defer cancel()
	_ = p.s.answer(ctx, requestID, decision{})
}

func (p *proc) askFor(requestID string) *perm {
	for _, pm := range p.asks {
		if pm.requestID == requestID {
			return pm
		}
	}
	return nil
}

// dropLocked forgets pm and announces it replied. It does nothing for a
// permission that is already gone, so every path may call it.
func (a *Adapter) dropLocked(pm *perm) {
	if a.perms[pm.id] != pm {
		return
	}
	delete(a.perms, pm.id)
	pm.p.asks = slices.DeleteFunc(pm.p.asks, func(x *perm) bool { return x == pm })
	a.emit(provider.Event{Type: provider.PermissionReplied, SessionID: pm.p.sid, PermissionID: pm.id})
	a.armLocked(pm.p) // the last answer of an idle child restarts its reap timer
}

// dropAllLocked drops every permission of p, oldest first: the child is gone or
// is being killed, so none of them can be answered.
func (a *Adapter) dropAllLocked(p *proc) {
	for len(p.asks) > 0 {
		a.dropLocked(p.asks[0])
	}
}

// cancelLocked drops the ask the child withdrew (control_cancel_request).
func (a *Adapter) cancelLocked(p *proc, requestID string) {
	if pm := p.askFor(requestID); pm != nil {
		a.dropLocked(pm)
	}
}

// ReplyPermission answers a pending permission: once allows the call, echoing its
// original input; reject denies it. Anything else is refused before a write. An id
// the adapter does not hold (answered, withdrawn, its child gone, or from before a
// restart) is ErrAlreadyResolved. The replied event is only queued, so the call
// never waits for the event consumer.
func (a *Adapter) ReplyPermission(ctx context.Context, sessionID, permissionID string, r provider.Reply) error {
	if r != provider.Once && r != provider.Reject {
		return errBadReply
	}
	a.mu.Lock()
	pm := a.perms[permissionID]
	if pm == nil || pm.p.sid != sessionID || pm.answering || pm.p.retiring {
		a.mu.Unlock()
		return provider.ErrAlreadyResolved
	}
	pm.answering = true
	// Reopened before the write: the child's next result may follow the answer at once.
	reopened, gen := a.reopenLocked(pm.p), pm.p.lateGen
	a.mu.Unlock()

	err := pm.p.s.answer(ctx, pm.requestID, decision{allow: r == provider.Once, input: pm.input})

	a.mu.Lock()
	defer a.mu.Unlock()
	pm.answering = false
	if err != nil && reopened {
		a.undoLateLocked(pm.p, gen)
	}
	switch {
	case errors.Is(err, errPipeClosed): // the child is gone; its exit drops the ask
		return provider.ErrAlreadyResolved
	case err != nil:
		return err // still pending: the human may answer again
	}
	a.dropLocked(pm)
	return nil
}

// UnresolvedPermissions lists the ids held by live children (in memory only: it
// is empty after a restart).
func (a *Adapter) UnresolvedPermissions(context.Context) ([]string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	ids := make([]string, 0, len(a.perms))
	for id := range a.perms {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids, nil
}
