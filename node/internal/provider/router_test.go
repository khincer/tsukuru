package provider_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"tsukuru/node/internal/provider"
	"tsukuru/node/internal/provider/fake"
)

// newRouter builds a Router over two fakes, a and b, logging into the returned buffer,
// and connects it for the test's lifetime.
func newRouter(t *testing.T) (*provider.Router, *fake.Fake, *fake.Fake, *bytes.Buffer) {
	t.Helper()
	a, b := fake.New(), fake.New()
	var log bytes.Buffer
	r := provider.NewRouter([]provider.Member{{Name: "a", P: a}, {Name: "b", P: b}},
		provider.RouterOptions{Log: slog.New(slog.NewTextHandler(&log, nil))})
	connect(t, r)
	return r, a, b, &log
}

// connect connects r until the test ends and drains its stream; cleanup waits for the
// stream to close.
func connect(t *testing.T, r *provider.Router) {
	t.Helper()
	out, err := r.Connect(t.Context())
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	done := make(chan struct{})
	go func() {
		for range out {
		}
		close(done)
	}()
	t.Cleanup(func() { <-done })
}

// quiet is a fake whose stream never carries the fake's events, so they claim nothing.
type quiet struct{ *fake.Fake }

func (q quiet) Connect(ctx context.Context) (<-chan provider.Event, error) {
	ch := make(chan provider.Event)
	context.AfterFunc(ctx, func() { close(ch) })
	return ch, nil
}

func list(t *testing.T, r *provider.Router) []provider.Session {
	t.Helper()
	ss, err := r.Sessions(context.Background())
	if err != nil {
		t.Fatalf("Sessions: %v", err)
	}
	return ss
}

func methods(f *fake.Fake) []string {
	var out []string
	for _, c := range f.Calls {
		out = append(out, c.Method+":"+c.SessionID)
	}
	return out
}

func TestRouterRoutesPromptToOwner(t *testing.T) {
	r, a, b, _ := newRouter(t)
	b.AddSession(provider.Session{ID: "s1"})
	list(t, r)
	if err := r.SendPrompt(context.Background(), "s1", "hi"); err != nil {
		t.Fatal(err)
	}
	if got := methods(b); !slices.Equal(got, []string{"SendPrompt:s1"}) {
		t.Fatalf("b calls = %v", got)
	}
	if len(a.Calls) != 0 {
		t.Fatalf("a calls = %v, want none", methods(a))
	}
	if o, ok := r.Owner("s1"); !ok || o != "b" {
		t.Fatalf("Owner = %q, %v; want b", o, ok)
	}
}

func TestRouterRoutesEveryCallToOwner(t *testing.T) {
	r, a, b, _ := newRouter(t)
	a.AddSession(provider.Session{ID: "s1"})
	b.Ask("s2", "p1")
	b.SetMessages("s2", []provider.Message{{ID: "m1", Role: "user"}})
	list(t, r)
	ctx := context.Background()
	if err := r.ReplyPermission(ctx, "s2", "p1", provider.Once); err != nil {
		t.Fatal(err)
	}
	if err := r.Abort(ctx, "s2"); err != nil {
		t.Fatal(err)
	}
	ms, err := r.Messages(ctx, "s2", 10)
	if err != nil || len(ms) != 1 {
		t.Fatalf("Messages = %v, %v", ms, err)
	}
	if _, err := r.Usage(ctx, "s2"); err != nil {
		t.Fatalf("Usage: %v", err)
	}
	if got := methods(b); !slices.Equal(got, []string{"ReplyPermission:s2", "Abort:s2"}) {
		t.Fatalf("b calls = %v", got)
	}
	if len(a.Calls) != 0 {
		t.Fatalf("a calls = %v, want none", methods(a))
	}
}

func TestRouterUnionListsWithProvider(t *testing.T) {
	r, a, b, _ := newRouter(t)
	a.AddSession(provider.Session{ID: "s1", Title: "one"})
	b.AddSession(provider.Session{ID: "s2", Title: "two"})
	got := list(t, r)
	want := []provider.Session{{ID: "s1", Title: "one", Provider: "a"}, {ID: "s2", Title: "two", Provider: "b"}}
	if !slices.Equal(got, want) {
		t.Fatalf("Sessions = %+v, want %+v", got, want)
	}
}

func TestRouterListingErrorSkipsMember(t *testing.T) {
	r, a, b, log := newRouter(t)
	a.SessionsErr = errors.New("down")
	a.AddSession(provider.Session{ID: "s1"})
	b.AddSession(provider.Session{ID: "s2"})
	got := list(t, r)
	if len(got) != 1 || got[0].ID != "s2" || got[0].Provider != "b" {
		t.Fatalf("Sessions = %+v, want only s2 from b", got)
	}
	// The member's error may carry a URL or path, so only a fixed line is logged.
	if !strings.Contains(log.String(), `msg="provider: listing sessions failed" provider=a`) || strings.Contains(log.String(), "down") {
		t.Fatalf("log = %q, want the fixed line without the member's error", log.String())
	}
}

func TestRouterListingFailsWhenEveryMemberFails(t *testing.T) {
	r, a, b, _ := newRouter(t)
	a.SessionsErr = errors.New("a down")
	b.SessionsErr = errors.New("b down")
	if _, err := r.Sessions(context.Background()); err == nil {
		t.Fatal("Sessions error = nil, want an error when no member answered")
	}
}

func TestUnknownSessionNotFound(t *testing.T) {
	r, _, _, _ := newRouter(t)
	ctx := context.Background()
	for name, err := range map[string]error{
		"SendPrompt":      r.SendPrompt(ctx, "nope", "hi"),
		"ReplyPermission": r.ReplyPermission(ctx, "nope", "p1", provider.Once),
		"Abort":           r.Abort(ctx, "nope"),
	} {
		if !errors.Is(err, provider.ErrSessionNotFound) {
			t.Errorf("%s err = %v, want ErrSessionNotFound", name, err)
		}
	}
	if _, err := r.Messages(ctx, "nope", 1); !errors.Is(err, provider.ErrSessionNotFound) {
		t.Errorf("Messages err = %v, want ErrSessionNotFound", err)
	}
	if _, err := r.Usage(ctx, "nope"); !errors.Is(err, provider.ErrSessionNotFound) {
		t.Errorf("Usage err = %v, want ErrSessionNotFound", err)
	}
}

func TestCollidingSessionIsRefused(t *testing.T) {
	r, a, b, log := newRouter(t)
	a.AddSession(provider.Session{ID: "s1"})
	b.AddSession(provider.Session{ID: "s1"})
	b.AddSession(provider.Session{ID: "s2"})
	got := list(t, r)
	if len(got) != 1 || got[0].ID != "s2" {
		t.Fatalf("Sessions = %+v, want only s2", got)
	}
	list(t, r) // a second listing must not log the collision again
	if err := r.SendPrompt(context.Background(), "s1", "hi"); !errors.Is(err, provider.ErrSessionCollision) {
		t.Fatalf("SendPrompt err = %v, want ErrSessionCollision", err)
	}
	if len(a.Calls)+len(b.Calls) != 0 {
		t.Fatalf("calls a=%v b=%v, want none", methods(a), methods(b))
	}
	if _, ok := r.Owner("s1"); ok {
		t.Fatal("Owner(s1) ok, want no owner for a colliding id")
	}
	if n := strings.Count(log.String(), provider.ErrSessionCollision.Error()); n != 1 {
		t.Fatalf("collision logged %d times, want 1:\n%s", n, log.String())
	}
}

func TestSeededOwnerRoutes(t *testing.T) {
	r, a, b, _ := newRouter(t)
	r.Seed(map[string]string{"s9": "b"})
	if err := r.ReplyPermission(context.Background(), "s9", "p1", provider.Once); err != nil {
		t.Fatal(err)
	}
	if got := methods(b); !slices.Equal(got, []string{"ReplyPermission:s9"}) {
		t.Fatalf("b calls = %v", got)
	}
	if len(a.Calls) != 0 {
		t.Fatalf("a calls = %v, want none", methods(a))
	}
}

func TestSeedDoesNotOverrideListing(t *testing.T) {
	for _, seedFirst := range []bool{true, false} {
		r, a, b, log := newRouter(t)
		a.AddSession(provider.Session{ID: "s1"})
		if seedFirst {
			r.Seed(map[string]string{"s1": "b"})
		}
		list(t, r)
		if !seedFirst {
			r.Seed(map[string]string{"s1": "b"})
		}
		if err := r.SendPrompt(context.Background(), "s1", "hi"); err != nil {
			t.Fatalf("seedFirst=%v: %v", seedFirst, err)
		}
		if got := methods(a); !slices.Equal(got, []string{"SendPrompt:s1"}) || len(b.Calls) != 0 {
			t.Fatalf("seedFirst=%v: a=%v b=%v, want the prompt at a only", seedFirst, got, methods(b))
		}
		if strings.Contains(log.String(), provider.ErrSessionCollision.Error()) {
			t.Fatalf("seedFirst=%v: a seed is not a collision:\n%s", seedFirst, log.String())
		}
	}
}

func TestSessionErrorsSplitByOwner(t *testing.T) {
	// b's stream is quiet: its event for s1 would otherwise claim s1 and make it collide.
	a, b := fake.New(), fake.New()
	r := provider.NewRouter([]provider.Member{{Name: "a", P: a}, {Name: "b", P: quiet{b}}}, provider.RouterOptions{})
	connect(t, r)
	a.AddSession(provider.Session{ID: "s1"})
	b.AddSession(provider.Session{ID: "s2"})
	a.Emit(provider.Event{Type: provider.SessionError, SessionID: "s1", Raw: []byte(`{"error":{"name":"A"}}`)})
	b.Emit(provider.Event{Type: provider.SessionError, SessionID: "s2", Raw: []byte(`{"error":{"name":"B"}}`)})
	// b also holds an error for s1, which it does not own: it must not be asked about s1.
	b.Emit(provider.Event{Type: provider.SessionError, SessionID: "s1", Raw: []byte(`{"error":{"name":"WRONG"}}`)})
	list(t, r)
	got, err := r.SessionErrors(context.Background(), []string{"s1", "s2", "unknown"})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]json.RawMessage{"s1": []byte(`{"name":"A"}`), "s2": []byte(`{"name":"B"}`)}
	if len(got) != len(want) || string(got["s1"]) != string(want["s1"]) || string(got["s2"]) != string(want["s2"]) {
		t.Fatalf("SessionErrors = %s, want %s", fmtErrs(got), fmtErrs(want))
	}
}

func TestSessionErrorsFailsWhenAnOwnerFails(t *testing.T) {
	r, a, b, _ := newRouter(t)
	a.AddSession(provider.Session{ID: "s1"})
	b.AddSession(provider.Session{ID: "s2"})
	list(t, r)
	b.SessionErrorsErr = errors.New("b down")
	if _, err := r.SessionErrors(context.Background(), []string{"s1", "s2"}); err == nil {
		t.Fatal("err = nil, want b's failure: a missing id would read as no failure")
	}
}

func fmtErrs(m map[string]json.RawMessage) string {
	b, _ := json.Marshal(m)
	return string(b)
}

func TestRouterStatusMapAndUnresolvedAreUnions(t *testing.T) {
	r, a, b, log := newRouter(t)
	a.Ask("s1", "p1")
	b.Ask("s2", "p2")
	ctx := context.Background()
	st, err := r.SessionStatusMap(ctx)
	if err != nil || st["s1"] != "busy" || st["s2"] != "busy" || len(st) != 2 {
		t.Fatalf("SessionStatusMap = %v, %v", st, err)
	}
	ps, err := r.UnresolvedPermissions(ctx)
	if err != nil || !slices.Equal(ps, []string{"p1", "p2"}) {
		t.Fatalf("UnresolvedPermissions = %v, %v", ps, err)
	}
	a.SessionStatusMapErr = errors.New("a down")
	if st, err = r.SessionStatusMap(ctx); err != nil || len(st) != 1 || st["s2"] != "busy" {
		t.Fatalf("SessionStatusMap with a down = %v, %v; want only s2", st, err)
	}
	if !strings.Contains(log.String(), `msg="provider: session statuses failed" provider=a`) || strings.Contains(log.String(), "down") {
		t.Fatalf("log = %q, want the fixed line without the member's error", log.String())
	}
	a.UnresolvedPermissionsErr = errors.New("a down")
	if _, err = r.UnresolvedPermissions(ctx); err == nil {
		t.Fatal("UnresolvedPermissions err = nil, want a's failure: a missing id would read as resolved")
	}
}

func TestRouterCapabilitiesAreTheOr(t *testing.T) {
	r, a, b, _ := newRouter(t)
	a.SetCapabilities(provider.Capabilities{StartSession: true})
	b.SetCapabilities(provider.Capabilities{Usage: true, Transcripts: true})
	want := provider.Capabilities{StartSession: true, Usage: true, Transcripts: true}
	if got := r.Capabilities(); got != want {
		t.Fatalf("Capabilities = %+v, want %+v", got, want)
	}
}

func TestRouterMembersAndAvailable(t *testing.T) {
	r, _, b, _ := newRouter(t)
	if got := r.Available(); !slices.Equal(got, []string{"a", "b"}) {
		t.Fatalf("Available = %v", got)
	}
	if p, ok := r.Member("b"); !ok || p != provider.Provider(b) {
		t.Fatalf("Member(b) = %v, %v", p, ok)
	}
	if _, ok := r.Member("zz"); ok {
		t.Fatal("Member(zz) ok, want false")
	}
}

// flaky is a fake whose Connect fails its first fails attempts with err.
type flaky struct {
	*fake.Fake
	mu       sync.Mutex
	fails    int
	err      error
	attempts int
	cancel   context.CancelFunc
}

func (f *flaky) Connect(ctx context.Context) (<-chan provider.Event, error) {
	f.mu.Lock()
	f.attempts++
	if f.fails > 0 {
		f.fails--
		f.mu.Unlock()
		return nil, f.err
	}
	ctx, f.cancel = context.WithCancel(ctx)
	f.mu.Unlock()
	return f.Fake.Connect(ctx)
}

// disconnect closes the member's stream while the router's ctx stays live.
func (f *flaky) disconnect() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cancel()
}

func (f *flaky) tries() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.attempts
}

// clock records the callbacks scheduled through After; the test fires them by hand.
type clock struct {
	mu      sync.Mutex
	pending []*timer
	waits   []time.Duration
}

type timer struct {
	c       *clock
	f       func()
	stopped bool
}

func (t *timer) Stop() bool {
	t.c.mu.Lock()
	defer t.c.mu.Unlock()
	was := !t.stopped
	t.stopped = true
	return was
}

func (c *clock) after(d time.Duration, f func()) provider.Stopper {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := &timer{c: c, f: f}
	c.pending = append(c.pending, t)
	c.waits = append(c.waits, d)
	return t
}

// live counts the scheduled callbacks neither fired nor stopped.
func (c *clock) live() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, t := range c.pending {
		if !t.stopped {
			n++
		}
	}
	return n
}

func (c *clock) scheduled() []time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.waits)
}

// fire runs every pending callback; with force, stopped ones too (a timer that fired
// just as it was stopped).
func (c *clock) fire(force bool) {
	c.mu.Lock()
	ts := c.pending
	c.pending = nil
	c.mu.Unlock()
	for _, t := range ts {
		if force || !t.stopped {
			t.f()
		}
	}
}

// syncWriter serialises writes into a buffer the test reads.
type syncWriter struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncWriter) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

type harness struct {
	r    *provider.Router
	a, b *flaky
	clk  *clock
	log  *syncWriter
	up   chan string // OnAvailable calls
	out  <-chan provider.Event
	ctx  context.Context
	stop context.CancelFunc
}

// newFlaky builds a Router over a and b, failing aFails and bFails times with err. It is
// not connected yet.
func newFlaky(t *testing.T, aFails, bFails int, err error) *harness {
	t.Helper()
	h := &harness{a: &flaky{Fake: fake.New(), fails: aFails, err: err}, b: &flaky{Fake: fake.New(), fails: bFails, err: err},
		clk: &clock{}, log: &syncWriter{}, up: make(chan string, 16)}
	h.r = provider.NewRouter([]provider.Member{{Name: "a", P: h.a}, {Name: "b", P: h.b}}, provider.RouterOptions{
		Log:         slog.New(slog.NewTextHandler(h.log, nil)),
		After:       h.clk.after,
		OnAvailable: func(name string) { h.up <- name },
	})
	h.ctx, h.stop = context.WithCancel(context.Background())
	t.Cleanup(h.stop)
	return h
}

func (h *harness) connect(t *testing.T) {
	t.Helper()
	out, err := h.r.Connect(h.ctx)
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	h.out = out
}

func statuses(r *provider.Router) map[string]provider.Status {
	out := map[string]provider.Status{}
	for _, s := range r.Statuses() {
		out[s.Name] = s
	}
	return out
}

func recv(t *testing.T, ch <-chan provider.Event) provider.Event {
	t.Helper()
	select {
	case ev, ok := <-ch:
		if !ok {
			t.Fatal("stream closed, want an event")
		}
		return ev
	case <-time.After(5 * time.Second):
		t.Fatal("no event within 5s")
	}
	return provider.Event{}
}

func waitUp(t *testing.T, h *harness) string {
	t.Helper()
	select {
	case n := <-h.up:
		return n
	case <-time.After(5 * time.Second):
		t.Fatal("OnAvailable not called within 5s")
	}
	return ""
}

func assertOpen(t *testing.T, ch <-chan provider.Event) {
	t.Helper()
	select {
	case ev, ok := <-ch:
		t.Fatalf("stream = %+v, %v; want open and empty", ev, ok)
	default:
	}
}

// eventually polls cond, with no fixed sleep, until it holds or 5s pass.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("%s: not within 5s", what)
		}
		runtime.Gosched()
	}
}

// drain reads ch until it closes, then closes the returned channel.
func drain(ch <-chan provider.Event) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		for range ch {
		}
		close(done)
	}()
	return done
}

func TestConnectWithNoMemberAvailable(t *testing.T) {
	h := newFlaky(t, 1, 1, errors.New("refused"))
	h.connect(t)
	if h.out == nil {
		t.Fatal("Connect channel = nil")
	}
	assertOpen(t, h.out)
	want := []provider.Status{{Name: "a", State: "unavailable", Reason: "not reachable"}, {Name: "b", State: "unavailable", Reason: "not reachable"}}
	if got := h.r.Statuses(); !slices.Equal(got, want) {
		t.Fatalf("Statuses = %+v, want %+v", got, want)
	}
	if got := h.r.Available(); len(got) != 0 {
		t.Fatalf("Available = %v, want none", got)
	}
	if got := h.clk.scheduled(); !slices.Equal(got, []time.Duration{30 * time.Second, 30 * time.Second}) {
		t.Fatalf("retries scheduled = %v, want two after the default 30s", got)
	}
	if _, err := h.r.Connect(h.ctx); err == nil || err.Error() != "provider: router already connected" {
		t.Fatalf("second Connect err = %v", err)
	}
}

func TestFailedMemberRetried(t *testing.T) {
	h := newFlaky(t, 0, 1, errors.New("refused"))
	h.connect(t)
	if n := waitUp(t, h); n != "a" {
		t.Fatalf("OnAvailable(%q), want a", n)
	}
	if s := statuses(h.r)["b"]; s.State != "unavailable" {
		t.Fatalf("b = %+v, want unavailable before the retry", s)
	}
	h.clk.fire(false)
	if s := statuses(h.r)["b"]; s.State != "available" || s.Reason != "" {
		t.Fatalf("b = %+v, want available after the retry", s)
	}
	if n := waitUp(t, h); n != "b" {
		t.Fatalf("OnAvailable(%q), want b", n)
	}
	h.b.Emit(provider.Event{Type: provider.SessionStatus, SessionID: "s2"})
	if ev := recv(t, h.out); ev.Provider != "b" || ev.SessionID != "s2" {
		t.Fatalf("event = %+v, want s2 from b", ev)
	}
	if len(h.up) != 0 {
		t.Fatalf("OnAvailable(%q) called again", <-h.up)
	}
	if got := h.r.Available(); !slices.Equal(got, []string{"a", "b"}) {
		t.Fatalf("Available = %v", got)
	}
	if h.clk.live() != 0 {
		t.Fatal("a retry is still scheduled for an available member")
	}
}

func TestEventsTaggedAndOwned(t *testing.T) {
	h := newFlaky(t, 0, 0, nil)
	h.connect(t)
	h.a.Emit(provider.Event{Type: provider.SessionStatus, SessionID: "s1"})
	if ev := recv(t, h.out); ev.Provider != "a" || ev.SessionID != "s1" {
		t.Fatalf("event = %+v, want s1 from a", ev)
	}
	if o, ok := h.r.Owner("s1"); !ok || o != "a" {
		t.Fatalf("Owner(s1) = %q, %v; want a", o, ok)
	}
}

func TestCollidingEventStillForwarded(t *testing.T) {
	h := newFlaky(t, 0, 0, nil)
	h.connect(t)
	h.a.Emit(provider.Event{Type: provider.SessionStatus, SessionID: "s1"})
	recv(t, h.out)
	h.b.Emit(provider.Event{Type: provider.SessionStatus, SessionID: "s1"})
	if ev := recv(t, h.out); ev.Provider != "b" || ev.SessionID != "s1" {
		t.Fatalf("event = %+v, want s1 from b", ev)
	}
	if err := h.r.SendPrompt(context.Background(), "s1", "hi"); !errors.Is(err, provider.ErrSessionCollision) {
		t.Fatalf("SendPrompt err = %v, want ErrSessionCollision", err)
	}
}

func TestClosedMemberMarkedDisconnected(t *testing.T) {
	h := newFlaky(t, 0, 0, nil)
	h.connect(t)
	h.a.disconnect()
	eventually(t, "a disconnected", func() bool { return statuses(h.r)["a"].Reason == "disconnected" })
	if s := statuses(h.r)["a"]; s.State != "unavailable" {
		t.Fatalf("a = %+v, want unavailable", s)
	}
	if _, ok := h.r.Member("a"); ok {
		t.Fatal("Member(a) ok after the disconnect")
	}
	if h.clk.live() != 0 || h.a.tries() != 1 {
		t.Fatalf("live retries = %d, tries = %d; a disconnected member is not retried", h.clk.live(), h.a.tries())
	}
	// The line is written outside the Router lock, just after the state changes.
	eventually(t, "disconnect logged", func() bool {
		return strings.Contains(h.log.String(), `msg="provider unavailable" provider=a reason=disconnected`)
	})
	assertOpen(t, h.out)
}

func TestStatusReasonIsFixed(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{errors.New("dial http://secret:4096: refused"), "not reachable"},
		{fmt.Errorf("secret pipe: %w", errors.ErrUnsupported), "not supported on this system"},
		{fmt.Errorf("secret 9.9.9: %w", provider.ErrUnsupportedVersion), "unsupported version"},
		{fmt.Errorf("secret password: %w", provider.ErrCredentialRejected), "credential rejected"},
	} {
		h := newFlaky(t, 1, 0, tc.err)
		h.connect(t)
		s := statuses(h.r)["a"]
		if s.Reason != tc.want || strings.Contains(s.Reason, "secret") {
			t.Fatalf("a = %+v, want reason %q", s, tc.want)
		}
		b, _ := json.Marshal(s)
		if want := `{"name":"a","status":"unavailable","reason":"` + tc.want + `"}`; string(b) != want {
			t.Fatalf("Status JSON = %s, want %s", b, want)
		}
		if l := h.log.String(); strings.Contains(l, "secret") || !strings.Contains(l, `msg="provider unavailable" provider=a reason="`+tc.want+`"`) {
			t.Fatalf("log = %q, want the fixed line without the member's error", l)
		}
	}
}

func TestUnavailableLoggedOnStateChangeOnly(t *testing.T) {
	h := newFlaky(t, 0, 3, errors.New("refused"))
	h.connect(t)
	h.clk.fire(false)
	h.clk.fire(false)
	if h.b.tries() != 3 {
		t.Fatalf("b tries = %d, want 3", h.b.tries())
	}
	if n := strings.Count(h.log.String(), "provider=b"); n != 1 {
		t.Fatalf("b logged %d times, want once:\n%s", n, h.log.String())
	}
}

func TestRoutedCallToUnavailableOwner(t *testing.T) {
	h := newFlaky(t, 0, 1, errors.New("refused"))
	h.connect(t)
	h.r.Seed(map[string]string{"s9": "b"})
	if err := h.r.SendPrompt(context.Background(), "s9", "hi"); !errors.Is(err, provider.ErrUnavailable) {
		t.Fatalf("SendPrompt err = %v, want ErrUnavailable", err)
	}
	if len(h.b.Calls) != 0 {
		t.Fatalf("b calls = %v, want none", methods(h.b.Fake))
	}
	if _, ok := h.r.Member("b"); ok {
		t.Fatal("Member(b) ok, want unavailable")
	}
	if got := h.r.Available(); !slices.Equal(got, []string{"a"}) {
		t.Fatalf("Available = %v, want [a]", got)
	}
}

func TestMembersUnavailableBeforeConnect(t *testing.T) {
	h := newFlaky(t, 0, 0, nil)
	if got := h.r.Available(); len(got) != 0 {
		t.Fatalf("Available = %v before Connect, want none", got)
	}
}

func TestOnAvailableNotCalledForNeverConnected(t *testing.T) {
	h := newFlaky(t, 0, 100, errors.New("refused"))
	h.connect(t)
	if n := waitUp(t, h); n != "a" {
		t.Fatalf("OnAvailable(%q), want a", n)
	}
	h.clk.fire(false)
	h.a.Emit(provider.Event{Type: provider.SessionStatus, SessionID: "s1"})
	recv(t, h.out)
	if len(h.up) != 0 {
		t.Fatalf("OnAvailable(%q), want no call for b", <-h.up)
	}
}

func TestRetriesStopAfterCancel(t *testing.T) {
	h := newFlaky(t, 0, 100, errors.New("refused"))
	h.connect(t)
	if h.clk.live() != 1 {
		t.Fatalf("live retries = %d, want 1", h.clk.live())
	}
	h.stop()
	<-drain(h.out)
	if h.clk.live() != 0 {
		t.Fatal("a retry is still scheduled after ctx is done")
	}
	h.clk.fire(true) // a timer that fired just as it was stopped
	if h.b.tries() != 1 {
		t.Fatalf("b tries = %d, want no attempt after ctx is done", h.b.tries())
	}
}

func TestOutputClosesAfterCtx(t *testing.T) {
	h := newFlaky(t, 0, 0, nil)
	h.connect(t)
	h.a.Emit(provider.Event{Type: provider.SessionStatus, SessionID: "s1"})
	recv(t, h.out)
	assertOpen(t, h.out)
	h.b.Emit(provider.Event{Type: provider.SessionStatus, SessionID: "s2"}) // may still be in flight when ctx ends
	h.stop()
	select {
	case <-drain(h.out):
	case <-time.After(5 * time.Second):
		t.Fatal("stream not closed within 5s of ctx done")
	}
}

// A member's own listing claims its sessions as soon as it connects: before Connect
// returns, with no event and no seed, so startup recovery already knows the owner.
func TestConnectClaimsListedSessions(t *testing.T) {
	a, b := quiet{fake.New()}, quiet{fake.New()}
	a.AddSession(provider.Session{ID: "sa"})
	b.AddSession(provider.Session{ID: "sb"})
	r := provider.NewRouter([]provider.Member{{Name: "a", P: a}, {Name: "b", P: b}}, provider.RouterOptions{})
	connect(t, r)
	for sid, want := range map[string]string{"sa": "a", "sb": "b"} {
		if got, ok := r.Owner(sid); !ok || got != want {
			t.Errorf("Owner(%s) = %q, %v right after Connect; want %s", sid, got, ok, want)
		}
	}
}

// A member that comes up on a retry has its listing claimed before OnAvailable runs, so
// the late recovery it triggers knows whose each session is. b is there so that a is not
// the sole member, which would own sa before any listing.
func TestRetryClaimsListedSessionsBeforeOnAvailable(t *testing.T) {
	a := &flaky{Fake: fake.New(), fails: 1, err: errors.New("refused")}
	a.AddSession(provider.Session{ID: "sa"})
	clk := &clock{}
	seen := make(chan string, 4)
	var r *provider.Router
	r = provider.NewRouter([]provider.Member{{Name: "a", P: a}, {Name: "b", P: quiet{fake.New()}}}, provider.RouterOptions{
		After: clk.after,
		OnAvailable: func(name string) {
			if name != "a" {
				return
			}
			o, _ := r.Owner("sa")
			seen <- o
		},
	})
	connect(t, r)
	if o, ok := r.Owner("sa"); ok {
		t.Fatalf("Owner(sa) = %q before a connected", o)
	}
	clk.fire(false)
	select {
	case o := <-seen:
		if o != "a" {
			t.Errorf("Owner(sa) when OnAvailable ran = %q, want a", o)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("OnAvailable not called within 5s")
	}
}

// A listing that fails on connect leaves the member available and is logged as fixed text.
func TestConnectListingFailureKeepsMemberAvailable(t *testing.T) {
	a := fake.New()
	a.SessionsErr = errors.New("GET http://secret:4096/session: 500")
	var log syncWriter
	r := provider.NewRouter([]provider.Member{{Name: "a", P: a}}, provider.RouterOptions{Log: slog.New(slog.NewTextHandler(&log, nil))})
	connect(t, r)
	if got := r.Available(); !slices.Equal(got, []string{"a"}) {
		t.Errorf("Available = %v, want [a]", got)
	}
	if l := log.String(); strings.Count(l, `msg="provider: listing sessions failed" provider=a`) != 1 || strings.Contains(l, "secret") {
		t.Errorf("log = %q, want one fixed line naming a", l)
	}
}

const uuidID = "0F8FAD5B-D9CB-469F-A165-70867728950E"

func TestSingleMemberOwnsUnlisted(t *testing.T) {
	r := provider.NewRouter([]provider.Member{{Name: "a", P: fake.New()}}, provider.RouterOptions{})
	if o, ok := r.Owner("old"); !ok || o != "a" {
		t.Fatalf("Owner(old) = %q, %v; want the sole member a even while it is unavailable", o, ok)
	}
	if err := r.SendPrompt(context.Background(), "old", "hi"); !errors.Is(err, provider.ErrUnavailable) {
		t.Fatalf("SendPrompt err = %v, want ErrUnavailable from the sole member", err)
	}
}

func TestIdShapeOwner(t *testing.T) {
	claude, opencode := quiet{fake.New()}, quiet{fake.New()}
	r := provider.NewRouter([]provider.Member{{Name: "claude", P: claude}, {Name: "opencode", P: opencode}},
		provider.RouterOptions{})
	connect(t, r)
	for id, want := range map[string]string{uuidID: "claude", strings.ToLower(uuidID): "claude", "ses_x": "opencode", "other": ""} {
		o, ok := r.Owner(id)
		if want == "" {
			if ok {
				t.Errorf("Owner(%s) = %q, want none", id, o)
			}
			continue
		}
		if !ok || o != want {
			t.Errorf("Owner(%s) = %q, %v; want %s", id, o, ok, want)
		}
	}
	for _, id := range []string{"0F8FAD5B-D9CB-469F-A165-70867728950", "0F8FAD5BD9CB469FA16570867728950E", "zF8FAD5B-D9CB-469F-A165-70867728950E"} {
		if o, ok := r.Owner(id); ok {
			t.Errorf("Owner(%s) = %q, want none for an id that is not a UUID", id, o)
		}
	}
	if err := r.SendPrompt(context.Background(), "ses_x", "hi"); err != nil {
		t.Fatal(err)
	}
	if got := methods(opencode.Fake); !slices.Equal(got, []string{"SendPrompt:ses_x"}) || len(claude.Calls) != 0 {
		t.Fatalf("opencode=%v claude=%v, want the prompt at opencode only", got, methods(claude.Fake))
	}

	r2 := provider.NewRouter([]provider.Member{{Name: "claude", P: fake.New()}, {Name: "b", P: fake.New()}},
		provider.RouterOptions{})
	if o, ok := r2.Owner("ses_x"); ok {
		t.Errorf("Owner(ses_x) = %q without opencode configured, want none", o)
	}
	if o, ok := r2.Owner(uuidID); !ok || o != "claude" {
		t.Errorf("Owner(uuid) = %q, %v; want claude", o, ok)
	}
}

func TestDerivedOwnerYieldsToListing(t *testing.T) {
	claude, opencode := quiet{fake.New()}, quiet{fake.New()}
	opencode.AddSession(provider.Session{ID: uuidID})
	r := provider.NewRouter([]provider.Member{{Name: "claude", P: claude}, {Name: "opencode", P: opencode}},
		provider.RouterOptions{})
	connect(t, r)
	if o, ok := r.Owner(uuidID); !ok || o != "opencode" {
		t.Fatalf("Owner(uuid) = %q, %v; want the listing's opencode", o, ok)
	}
	if err := r.SendPrompt(context.Background(), uuidID, "hi"); err != nil {
		t.Fatal(err)
	}
	if len(claude.Calls) != 0 {
		t.Fatalf("claude calls = %v, want none", methods(claude.Fake))
	}
}

func TestCollidingIdStaysRefused(t *testing.T) {
	claude, opencode := quiet{fake.New()}, quiet{fake.New()}
	claude.AddSession(provider.Session{ID: uuidID})
	opencode.AddSession(provider.Session{ID: uuidID})
	r := provider.NewRouter([]provider.Member{{Name: "claude", P: claude}, {Name: "opencode", P: opencode}},
		provider.RouterOptions{})
	connect(t, r)
	if o, ok := r.Owner(uuidID); ok {
		t.Fatalf("Owner(uuid) = %q, want none for a colliding id", o)
	}
	if err := r.SendPrompt(context.Background(), uuidID, "hi"); !errors.Is(err, provider.ErrSessionCollision) {
		t.Fatalf("SendPrompt err = %v, want ErrSessionCollision", err)
	}
}
