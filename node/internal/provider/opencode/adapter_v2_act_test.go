package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"

	"tsukuru/node/internal/provider"
	"tsukuru/node/internal/provider/opencode/ocstub"
)

const secretText = "s3cr3t prompt text"

// A one-time approval and a rejection are sent as {decision}, to the owning session's route.
func TestV2ReplyApproveReject(t *testing.T) {
	stub := ocstub.NewV2("")
	stub.Ask("s1", "p1")
	stub.Ask("s1", "p2")
	a := v2Adapter(t, stub, nil)
	if err := a.ReplyPermission(bg, "s1", "p1", provider.Once); err != nil {
		t.Fatal(err)
	}
	if err := a.ReplyPermission(bg, "s1", "p2", provider.Reject); err != nil {
		t.Fatal(err)
	}
	want := []string{
		`POST /api/session/s1/permission/p1/reply {"decision":"once"}`,
		`POST /api/session/s1/permission/p2/reply {"decision":"reject"}`,
	}
	if got := stub.Bodies(); !reflect.DeepEqual(got, want) {
		t.Fatalf("bodies %q, want %q", got, want)
	}
}

// "always" is never sent: any other reply is refused before a request is made.
func TestV2ReplyNeverAlways(t *testing.T) {
	stub := ocstub.NewV2("")
	stub.Ask("s1", "p1")
	a := v2Adapter(t, stub, nil)
	if err := a.ReplyPermission(bg, "s1", "p1", provider.Reply("always")); err == nil {
		t.Fatal("always was accepted")
	}
	if got := stub.Bodies(); len(got) != 0 {
		t.Fatalf("bodies %q, want none", got)
	}
}

// A permission someone else resolved is 404 PermissionNotFoundError: ErrAlreadyResolved.
func TestV2ReplyAlreadyResolved(t *testing.T) {
	stub := ocstub.NewV2("")
	stub.AddSession("s1")
	a := v2Adapter(t, stub, nil)
	if err := a.ReplyPermission(bg, "s1", "gone", provider.Once); !errors.Is(err, provider.ErrAlreadyResolved) {
		t.Fatalf("err = %v, want ErrAlreadyResolved", err)
	}
}

// The prompt is {text, delivery:"queue"}; the stub answers an inbox item, which is ignored.
func TestV2PromptBody(t *testing.T) {
	stub := ocstub.NewV2("")
	stub.AddSession("s1")
	a := v2Adapter(t, stub, nil)
	if err := a.SendPrompt(bg, "s1", "hi"); err != nil {
		t.Fatal(err)
	}
	got := stub.Bodies()
	if len(got) != 1 || !strings.HasPrefix(got[0], "POST /api/session/s1/prompt ") {
		t.Fatalf("bodies %q", got)
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(strings.TrimPrefix(got[0], "POST /api/session/s1/prompt ")), &body); err != nil ||
		!reflect.DeepEqual(body, map[string]any{"text": "hi", "delivery": "queue"}) {
		t.Fatalf("body %v (%v), want exactly text and delivery queue", body, err)
	}
}

func TestV2PromptSessionNotFound(t *testing.T) {
	a := v2Adapter(t, ocstub.NewV2(""), nil)
	err := a.SendPrompt(bg, "ghost", secretText)
	if !errors.Is(err, provider.ErrSessionNotFound) {
		t.Fatalf("err = %v, want ErrSessionNotFound", err)
	}
	if strings.Contains(err.Error(), secretText) {
		t.Fatalf("error leaks the prompt text: %v", err)
	}
}

// A busy session's 409 ConflictError is a plain error: not a missing session, no prompt text.
func TestV2Prompt409Plain(t *testing.T) {
	stub := ocstub.NewV2("")
	stub.AddSession("s1")
	stub.Conflict("s1")
	a := v2Adapter(t, stub, nil)
	err := a.SendPrompt(bg, "s1", secretText)
	var se *statusError
	if err == nil || errors.Is(err, provider.ErrSessionNotFound) || !errors.As(err, &se) || se.Code != 409 || strings.Contains(err.Error(), secretText) {
		t.Fatalf("err = %v, want a plain 409 without the prompt text", err)
	}
}

// Interrupt is sent with resume=false; an idle session ({interrupted:false}) is not an error,
// an unknown one is a plain 404.
func TestV2InterruptResumeFalse(t *testing.T) {
	stub := ocstub.NewV2("")
	stub.AddSession("idle")
	a := v2Adapter(t, stub, nil)
	if err := a.backend().interrupt(bg, "idle"); err != nil {
		t.Fatalf("idle session: %v", err)
	}
	if got, want := stub.Bodies(), []string{"POST /api/session/idle/interrupt?resume=false "}; !reflect.DeepEqual(got, want) {
		t.Fatalf("bodies %q, want %q", got, want)
	}
	err := a.backend().interrupt(bg, "ghost")
	if err == nil || errors.Is(err, provider.ErrSessionNotFound) || !sessionGone(err) {
		t.Fatalf("unknown session: %v, want the plain SessionNotFoundError", err)
	}
}

// order records the calls Abort makes, in order.
type order struct {
	backend
	mu       sync.Mutex
	calls    []string
	resolved map[string]bool // reply ids that answer ErrAlreadyResolved
	failed   map[string]bool // reply ids that fail otherwise
	keep     bool            // interrupt leaves the stub untouched (the permissions stay pending)
}

func (o *order) log(s string) { o.mu.Lock(); o.calls = append(o.calls, s); o.mu.Unlock() }

func (o *order) interrupt(ctx context.Context, sid string) error {
	o.log("interrupt " + sid)
	if o.keep {
		return nil
	}
	return o.backend.interrupt(ctx, sid)
}

func (o *order) permissions(ctx context.Context, sids []string) ([]perm, error) {
	o.log("permissions " + strings.Join(sids, ","))
	return o.backend.permissions(ctx, sids)
}

func (o *order) reply(ctx context.Context, sid, pid string, r provider.Reply) error {
	o.log("reply " + pid + " " + string(r))
	switch {
	case o.resolved[pid]:
		return provider.ErrAlreadyResolved
	case o.failed[pid]:
		return errors.New("boom")
	}
	return o.backend.reply(ctx, sid, pid, r)
}

func orderedAdapter(t *testing.T, stub *ocstub.V2, o *order) *Adapter {
	return v2Adapter(t, stub, func(b backend) backend { o.backend = b; return o })
}

// OpenCode interrupt removes the session pending permissions itself: Abort interrupts,
// reads the (now empty) list for that session only, and sends no reply.
func TestV2AbortInterruptRemovesPending(t *testing.T) {
	stub := ocstub.NewV2("")
	stub.Ask("s1", "p1")
	o := &order{}
	a := orderedAdapter(t, stub, o)
	if err := a.Abort(bg, "s1"); err != nil {
		t.Fatal(err)
	}
	if want := []string{"interrupt s1", "permissions s1"}; !reflect.DeepEqual(o.calls, want) {
		t.Fatalf("calls %q, want %q", o.calls, want)
	}
	if got := stub.Bodies(); len(got) != 1 || got[0] != "POST /api/session/s1/interrupt?resume=false " {
		t.Fatalf("bodies %q, want the one interrupt", got)
	}
}

// Whatever is still pending after the interrupt is rejected, in that order; a permission
// resolved meanwhile is fine, any other failure is returned.
func TestV2AbortInterruptThenReject(t *testing.T) {
	stub := ocstub.NewV2("")
	stub.Ask("s1", "p1")
	stub.Ask("s1", "p2")
	stub.Ask("s2", "p3")
	o := &order{keep: true, resolved: map[string]bool{"p1": true}}
	a := orderedAdapter(t, stub, o)
	if err := a.Abort(bg, "s1"); err != nil {
		t.Fatalf("Abort = %v, want ErrAlreadyResolved tolerated", err)
	}
	want := []string{"interrupt s1", "permissions s1", "reply p1 reject", "reply p2 reject"}
	if !reflect.DeepEqual(o.calls, want) {
		t.Fatalf("calls %q, want %q", o.calls, want)
	}
	if got := stub.Bodies(); !reflect.DeepEqual(got, []string{`POST /api/session/s1/permission/p2/reply {"decision":"reject"}`}) {
		t.Fatalf("bodies %q, want only p2 rejected (p3 belongs to s2)", got)
	}
	stub.Ask("s1", "p2") // the first Abort rejected it
	o2 := &order{keep: true, failed: map[string]bool{"p2": true}}
	if err := orderedAdapter(t, stub, o2).Abort(bg, "s1"); err == nil {
		t.Fatal("a failed reject was swallowed")
	}
}

// An interrupt that fails stops Abort: nothing is rejected on a session still running.
func TestV2AbortInterruptFailure(t *testing.T) {
	stub := ocstub.NewV2("")
	stub.Ask("s1", "p1")
	o := &order{}
	a := orderedAdapter(t, stub, o)
	if err := a.Abort(bg, "ghost"); err == nil || !sessionGone(err) {
		t.Fatalf("err = %v, want the interrupt 404", err)
	}
	if want := []string{"interrupt ghost"}; !reflect.DeepEqual(o.calls, want) {
		t.Fatalf("calls %q, want %q", o.calls, want)
	}
}

// An interrupt from outside (the OpenCode UI) is a failure for Tsukuru: the run idle message
// is interrupted, the detector reads it, and the event stream carries MessageAbortedError.
func TestV2ExternalInterruptFailsCommand(t *testing.T) {
	stub := ocstub.NewV2("")
	stub.Ask("s1", "p1")
	ch := connectV2(t, stub, func(*Adapter) {})
	for i := 0; i < 2; i++ { // synthetic asked, busy
		recv(t, ch)
	}
	stub.Interrupt("s1")
	var gotErr bool
	for i := 0; i < 3 && !gotErr; i++ {
		ev := recv(t, ch)
		gotErr = ev.Type == provider.SessionError && ev.SessionID == "s1" &&
			strings.Contains(string(ev.Raw), "MessageAbortedError") && strings.Contains(string(ev.Raw), "Aborted")
	}
	if !gotErr {
		t.Fatal("no session.error MessageAbortedError for the external interrupt")
	}
}

// Recovery asks the last run error of a session that may have been interrupted meanwhile.
func TestV2RecoveryInterruptedFailed(t *testing.T) {
	stub := ocstub.NewV2("")
	stub.Ask("s1", "p1")
	stub.Interrupt("s1")
	a := v2Adapter(t, stub, nil)
	got, err := a.SessionErrors(bg, []string{"s1"})
	if err != nil || len(got) != 1 || !strings.Contains(string(got["s1"]), "MessageAbortedError") {
		t.Fatalf("SessionErrors = %s, %v, want the MessageAbortedError of s1", got, err)
	}
}

// Abort from Tsukuru ends the run through the same interrupted idle message, so the stream
// shows the replied of the removed permission and then MessageAbortedError; the service has
// recorded CANCELLED by then and keeps it (commands.TestLateAbortedErrorNoChange).
func TestV2AbortThenLateInterruptedError(t *testing.T) {
	stub := ocstub.NewV2("")
	stub.Ask("s1", "p1")
	var ad *Adapter
	ch := connectV2(t, stub, func(a *Adapter) { ad = a })
	for i := 0; i < 2; i++ {
		recv(t, ch)
	}
	if err := ad.Abort(bg, "s1"); err != nil {
		t.Fatal(err)
	}
	var types []string
	for i := 0; i < 3; i++ {
		ev := recv(t, ch)
		types = append(types, ev.Type+":"+ev.PermissionID)
	}
	if want := []string{provider.PermissionReplied + ":p1", provider.SessionError + ":", provider.SessionStatus + ":"}; !reflect.DeepEqual(types, want) {
		t.Fatalf("events %q, want %q", types, want)
	}
}

// Ids are escaped into the path, so a reserved character cannot change the route.
func TestV2ReplyEscapesIDs(t *testing.T) {
	stub := ocstub.NewV2("")
	stub.Ask("s%41", "p%41")
	a := v2Adapter(t, stub, nil)
	if err := a.ReplyPermission(bg, "s%41", "p%41", provider.Once); err != nil {
		t.Fatal(err)
	}
	if got, want := stub.Bodies(), []string{`POST /api/session/s%2541/permission/p%2541/reply {"decision":"once"}`}; !reflect.DeepEqual(got, want) {
		t.Fatalf("bodies %q, want %q", got, want)
	}
}
