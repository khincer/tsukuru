package fake

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"tsukuru/node/internal/provider"
)

// next reads n queued events; the 5s guard only bounds a hang, nothing waits on it.
func next(t *testing.T, ch <-chan provider.Event, n int) []provider.Event {
	t.Helper()
	var out []provider.Event
	for range n {
		select {
		case ev, ok := <-ch:
			if !ok {
				t.Fatalf("channel closed after %d of %d events", len(out), n)
			}
			out = append(out, ev)
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out after %d of %d events", len(out), n)
		}
	}
	return out
}

func connect(t *testing.T) (*Fake, <-chan provider.Event) {
	t.Helper()
	f := New()
	ch, err := f.Connect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return f, ch
}

// shape renders an event as "type[:busy|idle]:permission_id" for order assertions.
func shape(ev provider.Event) string {
	s := ev.Type
	switch string(ev.Raw) {
	case `{"status":{"type":"busy"}}`:
		s += ":busy"
	case `{"status":{"type":"idle"}}`:
		s += ":idle"
	}
	return s + ":" + ev.PermissionID
}

func TestDefaultScriptRealOrder(t *testing.T) {
	f, ch := connect(t)
	f.Ask("s1", "p1")
	if err := f.ReplyPermission(context.Background(), "s1", "p1", provider.Once); err != nil {
		t.Fatal(err)
	}
	want := []string{"session.status:busy:", "permission.asked:p1", "permission.replied:p1", "session.status:idle:"}
	got := next(t, ch, 4)
	for i, ev := range got {
		if shape(ev) != want[i] || ev.SessionID != "s1" {
			t.Fatalf("event %d = %s (session %q), want %s", i, shape(ev), ev.SessionID, want[i])
		}
	}
	select {
	case ev := <-ch:
		t.Fatalf("unexpected extra event %s", shape(ev)) // no further busy after the reply
	default:
	}
}

func TestSecondReplyAlreadyResolved(t *testing.T) {
	ctx := context.Background()
	f, _ := connect(t)
	f.Ask("s1", "p1")
	if err := f.ReplyPermission(ctx, "s1", "p1", provider.Once); err != nil {
		t.Fatal(err)
	}
	if err := f.ReplyPermission(ctx, "s1", "p1", provider.Once); !errors.Is(err, provider.ErrAlreadyResolved) {
		t.Fatalf("second reply = %v, want ErrAlreadyResolved", err)
	}
	if len(f.Calls) != 1 {
		t.Fatalf("calls = %d, want 1 (the failed reply records none)", len(f.Calls))
	}

	// resolved elsewhere (TUI): the first reply here already loses
	f.Ask("s1", "p2")
	f.ResolveExternally("p2")
	if err := f.ReplyPermission(ctx, "s1", "p2", provider.Once); !errors.Is(err, provider.ErrAlreadyResolved) {
		t.Fatalf("reply after external resolve = %v, want ErrAlreadyResolved", err)
	}
	if len(f.Calls) != 1 {
		t.Fatalf("calls = %d, want still 1", len(f.Calls))
	}
}

func TestResolveExternallyEmitsRepliedOnly(t *testing.T) {
	f, ch := connect(t)
	f.Ask("s1", "p1")
	next(t, ch, 2)
	f.ResolveExternally("p1")
	got := next(t, ch, 1)
	if shape(got[0]) != "permission.replied:p1" || got[0].SessionID != "s1" {
		t.Fatalf("got %s (session %q)", shape(got[0]), got[0].SessionID)
	}
	select {
	case ev := <-ch:
		t.Fatalf("unexpected extra event %s", shape(ev))
	default:
	}
}

func TestFailedReplyIsRetryable(t *testing.T) {
	f, _ := connect(t)
	boom := errors.New("boom")
	f.OnReply = func(Call) ([]provider.Event, error) { return nil, boom }
	f.Ask("s1", "p1")
	if err := f.ReplyPermission(context.Background(), "s1", "p1", provider.Once); !errors.Is(err, boom) {
		t.Fatalf("got %v, want boom", err)
	}
	f.OnReply = func(Call) ([]provider.Event, error) { return nil, nil }
	if err := f.ReplyPermission(context.Background(), "s1", "p1", provider.Once); err != nil {
		t.Fatalf("retry after a failed reply = %v, want nil", err)
	}
}

func TestConnectClosesOnCtxDone(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	f := New()
	ch, err := f.Connect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	select {
	case _, ok := <-ch:
		if ok {
			t.Fatal("got an event, want a closed channel")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("channel not closed after ctx done")
	}
	f.Emit(provider.Event{Type: provider.SessionStatus}) // dropped, must not panic
	f.Ask("s1", "p1")                                    // same for the scripted emitters
	f.ResolveExternally("p1")
	if _, ok := <-ch; ok {
		t.Fatal("event delivered after close")
	}
}

func TestOnPromptDefault(t *testing.T) {
	ctx := context.Background()
	f, ch := connect(t)
	if err := f.SendPrompt(ctx, "s1", "hi"); err != nil {
		t.Fatal(err)
	}
	if err := f.SendPrompt(ctx, "s2", "yo"); err != nil {
		t.Fatal(err)
	}
	got := next(t, ch, 4)
	want := []string{"session.status:busy:", "permission.asked:p-1", "session.status:busy:", "permission.asked:p-2"}
	for i, ev := range got {
		if shape(ev) != want[i] || ev.SessionID != []string{"s1", "s1", "s2", "s2"}[i] {
			t.Fatalf("event %d = %s (session %q), want %s", i, shape(ev), ev.SessionID, want[i])
		}
	}
	if len(f.Calls) != 2 || f.Calls[0] != (Call{Method: "SendPrompt", SessionID: "s1", Text: "hi"}) {
		t.Fatalf("calls %+v", f.Calls)
	}
	// the asked permission is registered as pending: aborting s2 replies to p-2 only
	if err := f.Abort(ctx, "s2"); err != nil {
		t.Fatal(err)
	}
	if got := next(t, ch, 3); shape(got[2]) != "permission.replied:p-2" {
		t.Fatalf("abort events end with %s, want permission.replied:p-2", shape(got[2]))
	}
	if err := f.ReplyPermission(ctx, "s1", "p-1", provider.Once); err != nil {
		t.Fatal(err)
	}

	// a scripted OnPrompt replaces the default; its error fails the call
	boom := errors.New("boom")
	f.OnPrompt = func(Call) ([]provider.Event, error) { return nil, boom }
	if err := f.SendPrompt(ctx, "s1", "x"); !errors.Is(err, boom) {
		t.Fatalf("got %v, want boom", err)
	}
}

func TestAbortEmitsThree(t *testing.T) {
	ctx := context.Background()
	f, ch := connect(t)
	f.Ask("s1", "p1")
	f.Ask("s1", "p2")
	f.Ask("s2", "p3")
	next(t, ch, 6)

	if err := f.Abort(ctx, "s1"); err != nil {
		t.Fatal(err)
	}
	got := next(t, ch, 4) // error, idle, then replied for each pending pid of s1
	want := []string{"session.error:", "session.status:idle:", "permission.replied:p1", "permission.replied:p2"}
	for i, ev := range got {
		if shape(ev) != want[i] || ev.SessionID != "s1" {
			t.Fatalf("event %d = %s (session %q), want %s", i, shape(ev), ev.SessionID, want[i])
		}
	}
	if !strings.Contains(string(got[0].Raw), `"MessageAbortedError"`) {
		t.Fatalf("session.error raw = %s", got[0].Raw)
	}
	if err := f.ReplyPermission(ctx, "s1", "p1", provider.Once); !errors.Is(err, provider.ErrAlreadyResolved) {
		t.Fatalf("reply after abort = %v, want ErrAlreadyResolved", err)
	}

	// s2's permission is untouched: one pending pid -> exactly three events
	if err := f.Abort(ctx, "s2"); err != nil {
		t.Fatal(err)
	}
	got = next(t, ch, 3)
	want = []string{"session.error:", "session.status:idle:", "permission.replied:p3"}
	for i, ev := range got {
		if shape(ev) != want[i] || ev.SessionID != "s2" {
			t.Fatalf("event %d = %s (session %q), want %s", i, shape(ev), ev.SessionID, want[i])
		}
	}
	// nothing pending: error and idle only
	if err := f.Abort(ctx, "s2"); err != nil {
		t.Fatal(err)
	}
	next(t, ch, 2)
	select {
	case ev := <-ch:
		t.Fatalf("unexpected extra event %s", shape(ev))
	default:
	}
	if last := f.Calls[len(f.Calls)-1]; last != (Call{Method: "Abort", SessionID: "s2"}) {
		t.Fatalf("last call %+v", last)
	}
}

func TestAddSession(t *testing.T) {
	ctx := context.Background()
	f, _ := connect(t)
	seeded := provider.Session{ID: "s0", ProjectID: "prj", Directory: "/d", Title: "t", Updated: 5}
	f.AddSession(seeded)
	f.Ask("s1", "p1")
	f.Ask("s1", "p2") // same session: listed once
	f.Ask("s0", "p3") // seeded session: not replaced
	got, err := f.Sessions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := []provider.Session{seeded, {ID: "s1", ProjectID: "fake"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}

	boom := errors.New("boom")
	f.SessionsErr = boom
	if got, err := f.Sessions(ctx); !errors.Is(err, boom) || got != nil {
		t.Fatalf("got %+v, %v, want nil, boom", got, err)
	}
}

// UnresolvedPermissions mirrors the asked/resolved state ReplyPermission already keeps:
// only permissions asked and not yet resolved are reported, sorted so the answer is stable.
func TestUnresolvedPermissions(t *testing.T) {
	ctx := context.Background()
	f, _ := connect(t)
	f.Ask("s1", "p3") // asked in reverse order: the answer must still be sorted
	f.Ask("s2", "p2")
	f.Ask("s2", "p1")
	got, err := f.UnresolvedPermissions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"p1", "p2", "p3"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q, want %q sorted", got, want)
	}

	// resolved elsewhere (TUI): only what is left stays unresolved
	f.ResolveExternally("p1")
	if got, err := f.UnresolvedPermissions(ctx); err != nil || !reflect.DeepEqual(got, []string{"p2", "p3"}) {
		t.Fatalf("after external resolve: got %q, %v, want [p2 p3]", got, err)
	}

	// a reply through the fake resolves it too, leaving nothing pending
	if err := f.ReplyPermission(ctx, "s1", "p3", provider.Once); err != nil {
		t.Fatal(err)
	}
	if err := f.ReplyPermission(ctx, "s2", "p2", provider.Once); err != nil {
		t.Fatal(err)
	}
	if got, err := f.UnresolvedPermissions(ctx); err != nil || len(got) != 0 {
		t.Fatalf("got %q, %v, want empty, nil", got, err)
	}
}

// SessionStatusMap reports what the scripted status events said. A session never
// given a status stays absent: absence is the caller's "idle" signal, so reporting
// it idle here would erase the distinction recovery depends on.
func TestSessionStatusMapOmitsUnknownSessions(t *testing.T) {
	ctx := context.Background()
	f, _ := connect(t)
	f.AddSession(provider.Session{ID: "s0"}) // listed, but never given a status
	f.Ask("s1", "p1")                        // busy
	f.Ask("s2", "p2")                        // busy, then the reply below makes it idle
	if err := f.ReplyPermission(ctx, "s2", "p2", provider.Once); err != nil {
		t.Fatal(err)
	}
	got, err := f.SessionStatusMap(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"s1": "busy", "s2": "idle"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
	for _, unknown := range []string{"s0", "sZ"} {
		if _, ok := got[unknown]; ok {
			t.Errorf("session %q is absent-by-contract, got status %q", unknown, got[unknown])
		}
	}

	// a status event with no session id must not conjure an empty-id session
	f.Emit(provider.Event{Type: provider.SessionStatus, Raw: []byte(`{"status":{"type":"busy"}}`)})
	if got, _ := f.SessionStatusMap(ctx); len(got) != 2 {
		t.Fatalf("got %q, want still the two known sessions", got)
	}

	// the answer is the caller's: writing to it must not reach the fake's own state
	got["s1"] = "tampered"
	if again, _ := f.SessionStatusMap(ctx); again["s1"] != "busy" {
		t.Fatalf("got %q, want the caller's write to be discarded", again)
	}

	// a fresh fake knows nothing at all
	fresh, err := New().SessionStatusMap(ctx)
	if err != nil || len(fresh) != 0 {
		t.Fatalf("fresh fake: got %q, %v, want empty, nil", fresh, err)
	}
}

// Recovery degrades instead of guessing, so a failing truth query must surface as an
// error and an empty answer (batch 2B drives recovery's skip through these seams).
func TestTruthQueryErrorsSurface(t *testing.T) {
	ctx := context.Background()
	boom := errors.New("boom")
	f, _ := connect(t)
	f.Ask("s1", "p1")
	f.UnresolvedPermissionsErr = boom
	f.SessionStatusMapErr = boom
	if got, err := f.UnresolvedPermissions(ctx); !errors.Is(err, boom) || len(got) != 0 {
		t.Fatalf("UnresolvedPermissions: got %q, %v, want empty, boom", got, err)
	}
	if got, err := f.SessionStatusMap(ctx); !errors.Is(err, boom) || len(got) != 0 {
		t.Fatalf("SessionStatusMap: got %q, %v, want empty, boom", got, err)
	}
	f.UnresolvedPermissionsErr, f.SessionStatusMapErr = nil, nil
	if _, err := f.UnresolvedPermissions(ctx); err != nil {
		t.Fatalf("cleared seam still fails: %v", err)
	}
}

// Every event the fake emits carries the project of its session's list entry.
func TestEmitStampsProject(t *testing.T) {
	ctx := context.Background()
	f, ch := connect(t)
	f.AddSession(provider.Session{ID: "s1", ProjectID: "fake"})
	f.AddSession(provider.Session{ID: "s2", ProjectID: "other"})
	f.Ask("s1", "p1")             // busy + asked
	f.ResolveExternally("p1")     // replied
	f.SendPrompt(ctx, "s1", "hi") // OnPrompt: busy + asked
	f.Abort(ctx, "s1")            // error, idle, replied
	f.Ask("s2", "p9")
	f.Emit(provider.Event{Type: provider.SessionStatus, SessionID: "ghost"})
	f.Emit(provider.Event{Type: provider.SessionStatus, SessionID: "s1", ProjectID: "explicit"})
	for i, ev := range next(t, ch, 12) {
		want := map[string]string{"s1": "fake", "s2": "other", "ghost": ""}[ev.SessionID]
		if i == 11 {
			want = "explicit" // a stamped event is never overwritten
		}
		if ev.ProjectID != want {
			t.Errorf("event %d (%s %s): ProjectID %q, want %q", i, ev.Type, ev.SessionID, ev.ProjectID, want)
		}
	}
}

// SessionErrors answers from the session.error events emitted: the error object of
// the newest one, filtered to the asked ids, gone once the session goes busy again.
func TestSessionErrors(t *testing.T) {
	ctx := context.Background()
	f, _ := connect(t)
	f.Ask("s1", "p1")
	f.Ask("s2", "p2")
	if err := f.Abort(ctx, "s1"); err != nil {
		t.Fatal(err)
	}
	got, err := f.SessionErrors(ctx, []string{"s1", "s2", "sZ"})
	want := map[string]json.RawMessage{"s1": json.RawMessage(`{"name":"MessageAbortedError","data":{"message":"Aborted"}}`)}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %s, %v, want %s", got, err, want)
	}
	if got, _ := f.SessionErrors(ctx, []string{"s2"}); len(got) != 0 {
		t.Fatalf("unrequested/clean session: %s", got)
	}
	f.Ask("s1", "p3") // busy again: a new run, clean newest message
	if got, _ := f.SessionErrors(ctx, []string{"s1"}); len(got) != 0 {
		t.Fatalf("after busy: %s", got)
	}
	boom := errors.New("boom")
	f.SessionErrorsErr = boom
	if got, err := f.SessionErrors(ctx, []string{"s1"}); !errors.Is(err, boom) || got != nil {
		t.Fatalf("got %s, %v, want nil, boom", got, err)
	}
}

func msgs(ids ...string) []provider.Message {
	var out []provider.Message
	for i, id := range ids {
		out = append(out, provider.Message{ID: id, Role: "user", Time: int64(i + 1),
			Parts: []provider.Part{{Type: "text", Text: "t-" + id}}})
	}
	return out
}

func TestFakeMessagesNewestLimitOldestFirst(t *testing.T) {
	f := New()
	f.SetMessages("s1", msgs("a", "b", "c"))
	got, err := f.Messages(context.Background(), "s1", 2)
	if err != nil {
		t.Fatal(err)
	}
	if want := msgs("a", "b", "c")[1:]; !reflect.DeepEqual(got, want) {
		t.Errorf("Messages(s1, 2) = %+v, want the last two oldest-first %+v", got, want)
	}
	if all, _ := f.Messages(context.Background(), "s1", 99); len(all) != 3 {
		t.Errorf("limit above the count returned %d messages, want 3", len(all))
	}
}

func TestFakeMessagesUnknownSession(t *testing.T) {
	if _, err := New().Messages(context.Background(), "nope", 5); !errors.Is(err, provider.ErrSessionNotFound) {
		t.Errorf("err = %v, want ErrSessionNotFound", err)
	}
}

func TestFakeMessagesCancelledCtx(t *testing.T) {
	f := New()
	f.SetMessages("s1", msgs("a"))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := f.Messages(ctx, "s1", 5); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
}

func TestFakeMessagesLimitZeroEmpty(t *testing.T) {
	f := New()
	f.SetMessages("s1", msgs("a"))
	for _, n := range []int{0, -3} {
		got, err := f.Messages(context.Background(), "s1", n)
		if err != nil || got == nil || len(got) != 0 {
			t.Errorf("Messages(limit %d) = %#v, %v; want an empty non-nil slice", n, got, err)
		}
	}
}

func TestFakeMessagesErrField(t *testing.T) {
	f := New()
	f.SetMessages("s1", msgs("a"))
	f.MessagesErr = context.DeadlineExceeded
	if got, err := f.Messages(context.Background(), "s1", 5); !errors.Is(err, context.DeadlineExceeded) || got != nil {
		t.Errorf("Messages = %v, %v; want nil and MessagesErr", got, err)
	}
}

func TestFakeSetMessagesSeesSession(t *testing.T) {
	f := New()
	f.SetMessages("s9", msgs("a"))
	ss, _ := f.Sessions(context.Background())
	if len(ss) != 1 || ss[0].ID != "s9" {
		t.Errorf("Sessions = %+v, want s9 registered", ss)
	}
	f.SetMessages("s9", msgs("a", "b")) // a second seed must not list it twice
	if ss, _ = f.Sessions(context.Background()); len(ss) != 1 {
		t.Errorf("Sessions = %+v after re-seeding, want one", ss)
	}
}

func TestFakeMessagesReturnsCopy(t *testing.T) {
	f := New()
	f.SetMessages("s1", msgs("a"))
	got, _ := f.Messages(context.Background(), "s1", 5)
	got[0].ID = "mutated"
	got[0].Parts[0].Text = "mutated"
	again, _ := f.Messages(context.Background(), "s1", 5)
	if again[0].ID != "a" || again[0].Parts[0].Text != "t-a" {
		t.Errorf("the fake changed through a returned slice: %+v", again[0])
	}
}

func usageOf(in int64, cost float64) *provider.Usage {
	return &provider.Usage{Source: "session_total", InputTokens: &in, CostUSD: &cost}
}

func TestFakeUsageReturnsSeeded(t *testing.T) {
	f := New()
	if !f.Capabilities().Usage {
		t.Fatal("the fake must report the usage capability by default")
	}
	f.SeedUsage("s1", usageOf(7, 0.25))
	got, err := f.Usage(context.Background(), "s1")
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || got.Source != "session_total" || *got.InputTokens != 7 || *got.CostUSD != 0.25 {
		t.Fatalf("Usage = %+v, want the seeded value", got)
	}
	got.Source = "mutated"
	*got.InputTokens = 99
	again, _ := f.Usage(context.Background(), "s1")
	if again.Source != "session_total" || *again.InputTokens != 7 {
		t.Errorf("the fake changed through a returned value: %+v", again)
	}
}

func TestFakeUsageUnknownSession(t *testing.T) {
	f := New()
	got, err := f.Usage(context.Background(), "nope")
	if got != nil || !errors.Is(err, provider.ErrSessionNotFound) {
		t.Fatalf("Usage = %+v, %v; want nil and ErrSessionNotFound", got, err)
	}
}

func TestFakeUsageCancelledCtx(t *testing.T) {
	f := New()
	f.SeedUsage("s1", usageOf(1, 1))
	f.UsageErr = errors.New("boom")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	got, err := f.Usage(ctx, "s1")
	if got != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("Usage = %+v, %v; want nil and context.Canceled (it wins over UsageErr)", got, err)
	}
}

func TestFakeUsageUnseededIsNilNil(t *testing.T) {
	f := New()
	f.SetMessages("s1", msgs("a")) // a known session with no usage seeded
	got, err := f.Usage(context.Background(), "s1")
	if got != nil || err != nil {
		t.Fatalf("Usage = %+v, %v; want nil, nil (known session, no data)", got, err)
	}
	f.SeedUsage("s2", nil) // seeding nil lists the session without data
	if got, err = f.Usage(context.Background(), "s2"); got != nil || err != nil {
		t.Fatalf("Usage after SeedUsage(nil) = %+v, %v; want nil, nil", got, err)
	}
}

func TestFakeUsageErr(t *testing.T) {
	f := New()
	f.SeedUsage("s1", usageOf(1, 1))
	want := errors.New("provider down")
	f.UsageErr = want
	got, err := f.Usage(context.Background(), "s1")
	if got != nil || !errors.Is(err, want) {
		t.Fatalf("Usage = %+v, %v; want nil and UsageErr", got, err)
	}
}

func TestFakeCapabilitiesDefaults(t *testing.T) {
	want := provider.Capabilities{StartSession: true, PermissionsDurable: true, Transcripts: true, QueuedPrompts: true, Usage: true}
	if got := New().Capabilities(); got != want {
		t.Fatalf("Capabilities() = %+v, want %+v", got, want)
	}
}

func TestFakeCapabilitiesOverride(t *testing.T) {
	f := New()
	c := f.Capabilities()
	c.PermissionsDurable = false
	f.SetCapabilities(c)
	want := provider.Capabilities{StartSession: true, Transcripts: true, QueuedPrompts: true, Usage: true}
	if got := f.Capabilities(); got != want {
		t.Fatalf("Capabilities() = %+v, want %+v", got, want)
	}
	if got := New().Capabilities(); !got.PermissionsDurable {
		t.Fatalf("a new fake lost its default after another was overridden: %+v", got)
	}
}
