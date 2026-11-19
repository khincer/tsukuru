// Package opencode is the OpenCode >= 1.18.33, < 2.0.0 HTTP/SSE implementation of provider.Provider.
package opencode

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"tsukuru/node/internal/provider"
)

// MinVersion is the oldest OpenCode whose /event and permission API this adapter targets.
const MinVersion = "1.18.33"

// MaxVersion is the first OpenCode the 1.x backend does not target (exclusive bound).
const MaxVersion = "2.0.0"

const chanCap = 256

// Config holds the connection settings. The password is unexported and redacted
// from every formatted rendering.
type Config struct {
	URL         string
	password    string
	IdleTimeout time.Duration                   // no frame for this long forces a reconnect; 0 means 30s
	Backoff     func(attempt int) time.Duration // wait before reconnect attempt n (from 0); nil means 250ms..10s with jitter
}

func NewConfig(url, password string) Config { return Config{URL: url, password: password} }

func (c Config) String() string   { return "opencode.Config{URL:" + c.safeURL() + ", password:***}" }
func (c Config) GoString() string { return c.String() }
func (c Config) LogValue() slog.Value {
	return slog.GroupValue(slog.String("url", c.safeURL()), slog.String("password", "***"))
}

// safeURL renders scheme://host only, so userinfo, path and query never reach a
// log even when the URL was not validated by New. Anything unparsable is hidden.
func (c Config) safeURL() string {
	u, err := url.Parse(c.URL)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "<invalid>"
	}
	return u.Scheme + "://" + u.Host
}

// Adapter is the OpenCode provider. Errors never include the password.
type Adapter struct {
	c           *client
	idle        time.Duration // read by pump only, after Connect has defaulted it
	backoff     func(int) time.Duration
	now         func() time.Time                           // nil means time.Now; tests inject a clock
	runs        bool                                       // v2: track finished runs and reconnect while busy; set where v2 is selected
	sleep       func(context.Context, time.Duration) error // nil waits on a timer; tests record the re-read waits
	safetyTimer func(f func()) stopper                     // nil means time.AfterFunc(safetyV2, f); tests inject a fake

	mu      sync.Mutex
	started bool
	be      backend // v1 until Connect selects; always read through backend()
	queued  bool    // Capabilities.QueuedPrompts; set by Connect after the version probe
	usage   bool    // Capabilities.Usage; set by Connect after the version probe
}

// Capabilities reports what this adapter supports, without any I/O. Permissions are
// durable (OpenCode keeps them across a Node restart), transcripts are real and a session can
// be created in a folder (1.x unverified); an "always" reply is not offered. QueuedPrompts and Usage are final once
// Connect has returned: true on a 2.x server, false on 1.x (QueuedPrompts unverified, kept
// conservative; Usage has no 1.x source).
func (a *Adapter) Capabilities() provider.Capabilities {
	a.mu.Lock()
	defer a.mu.Unlock()
	return provider.Capabilities{StartSession: true, PermissionsDurable: true, Transcripts: true, QueuedPrompts: a.queued, Usage: a.usage}
}

// New validates the URL: no userinfo, http(s) only, and plain http only to loopback.
// Errors never echo the URL itself, which could carry credentials.
func New(cfg Config) (*Adapter, error) {
	u, err := url.Parse(cfg.URL)
	switch {
	case err != nil:
		return nil, errors.New("opencode: invalid URL")
	case u.User != nil:
		return nil, errors.New("opencode: URL must not contain credentials")
	case u.Scheme != "http" && u.Scheme != "https":
		return nil, errors.New("opencode: URL scheme must be http or https")
	case u.Scheme == "http" && !loopback(u.Hostname()):
		return nil, fmt.Errorf("opencode: http is only allowed for loopback hosts, use https for %q", u.Hostname())
	}
	c := newClient(strings.TrimRight(cfg.URL, "/"), cfg.password)
	a := &Adapter{c: c, be: v1{c}, idle: cfg.IdleTimeout, backoff: cfg.Backoff}
	if a.backoff == nil {
		a.backoff = defaultBackoff
	}
	return a, nil
}

func loopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// backend returns the selected backend; v1 until Connect selects one.
func (a *Adapter) backend() backend {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.be
}

// versionOK reports whether v is a strict x.y.z version with MinVersion <= v < MaxVersion.
func versionOK(v string) bool { return versionIn(v, MinVersion, MaxVersion) }

// versionIn reports whether v is a strict x.y.z version with lo <= v < hi.
func versionIn(v, lo, hi string) bool {
	parse := func(s string) (n [3]int, ok bool) {
		parts := strings.Split(s, ".")
		if len(parts) != 3 {
			return n, false
		}
		for i, p := range parts {
			var err error
			if n[i], err = strconv.Atoi(p); err != nil || n[i] < 0 {
				return n, false
			}
		}
		return n, true
	}
	got, ok := parse(v)
	min, _ := parse(lo)
	max, _ := parse(hi)
	return ok && slices.Compare(got[:], min[:]) >= 0 && slices.Compare(got[:], max[:]) < 0
}

// Connect runs the health and version gate, subscribes to /event, waits for
// server.connected and only then returns the channel. A Connect that fails leaves the
// adapter as if it had never been called, so it may be called again; one that succeeded
// refuses a second call, and a call made while another is running is refused too.
// A lost or silent stream is reconnected internally (backoff, then a resync that
// synthesizes whatever was missed); the channel closes only when ctx is done.
func (a *Adapter) Connect(ctx context.Context) (<-chan provider.Event, error) {
	a.mu.Lock()
	again, idle := a.started, a.idle
	a.started = true
	a.mu.Unlock()
	if again {
		return nil, errors.New("opencode: Connect already called")
	}
	ch, err := a.connect(ctx)
	if err != nil {
		a.mu.Lock()
		a.be, a.runs, a.queued, a.usage = v1{a.c}, false, false, false
		a.idle = idle
		a.started = false
		a.mu.Unlock()
		return nil, err
	}
	return ch, nil
}

// connect is one attempt: probe, select the backend, attach. Nothing it started outlives an error.
func (a *Adapter) connect(ctx context.Context) (<-chan provider.Event, error) {
	be, err := a.probe(ctx)
	if err != nil {
		return nil, err
	}
	a.mu.Lock()
	a.be = be
	_, a.runs = be.(v2)
	a.queued = a.runs
	a.usage = a.runs
	a.mu.Unlock()
	return a.start(ctx)
}

// MinVersionV2 and MaxVersionV2 bound the OpenCode 2.x servers the v2 backend targets
// (MaxVersionV2 is exclusive).
const (
	MinVersionV2 = "2.0.29"
	MaxVersionV2 = "3.0.0"
)

// supportedBoth is the suffix of every version-gate refusal: both ranges.
const supportedBoth = "supported versions are OpenCode 1.x >= " + MinVersion + ", < " + MaxVersion +
	" and OpenCode 2.x >= " + MinVersionV2 + ", < " + MaxVersionV2

// credHint is the version-neutral text of a 401 from the server. It never carries the
// password, a header or a body.
const credHint = "OpenCode rejected the credential (missing or wrong); set TSUKURU_OPENCODE_PASSWORD " +
	"to the OpenCode server password, and start OpenCode with OPENCODE_SERVER_PASSWORD set to the same value"

// credentialError is a 401 turned into guidance; it still matches errUnauthorized.
type credentialError struct{ err error }

func (e *credentialError) Error() string { return "opencode: 401 unauthorized: " + credHint }
func (e *credentialError) Unwrap() error { return e.err }

// Is lets the Router report a rejected credential as such.
func (e *credentialError) Is(target error) bool { return target == provider.ErrCredentialRejected }

// versionError is a version-gate refusal: its text is the message as it always was, and it
// matches provider.ErrUnsupportedVersion so the Router reports it as such.
type versionError struct{ msg string }

func (e *versionError) Error() string        { return e.msg }
func (e *versionError) Is(target error) bool { return target == provider.ErrUnsupportedVersion }

func unsupportedVersion(format string, args ...any) error {
	return &versionError{fmt.Sprintf(format, args...)}
}

// probe is the health and version gate; it returns the backend for the server it found.
// A 401 is a credential error, and a reply that is not accepted 1.x health falls through to /api/info for the 2.x range.
func (a *Adapter) probe(ctx context.Context) (backend, error) {
	h, err := a.c.Health(ctx)
	var se *statusError
	switch {
	case err == nil && !h.Healthy:
		return nil, errors.New("opencode: server reports unhealthy")
	case err == nil && versionOK(h.Version):
		return v1{a.c}, nil
	case err == nil && versionIn(h.Version, "0.0.0", MaxVersion):
		return nil, unsupportedVersion("opencode: server version %q is not supported; %s", h.Version, supportedBoth)
	case err == nil:
		// A 2.x or unparsable version in 1.x-shaped health: only /api/info can confirm 2.x.
	case errors.Is(err, errUnauthorized):
		return nil, &credentialError{err}
	case !errors.Is(err, errNotV1Health) && !errors.As(err, &se):
		return nil, err // transport failure: unchanged
	}
	v, err := a.c.info(ctx)
	switch {
	case errors.Is(err, errUnauthorized):
		return nil, &credentialError{err}
	case errors.Is(err, errNotOpenCode) || errors.As(err, &se):
		return nil, unsupportedVersion("opencode: the server did not identify as OpenCode 1.x or 2.x; %s", supportedBoth)
	case err != nil:
		return nil, err
	case !versionIn(v, MinVersionV2, MaxVersionV2):
		return nil, unsupportedVersion("opencode: server version %q is not supported; %s", v, supportedBoth)
	}
	return v2{a.c}, nil
}

// start attaches to the selected backend and runs the pump; Connect's gate has passed.
func (a *Adapter) start(ctx context.Context) (<-chan provider.Event, error) {
	if a.idle <= 0 {
		a.idle = a.backend().idle()
	}
	tr := newTracker()
	s, evs, err := a.attach(ctx, tr)
	if err != nil {
		return nil, err
	}
	ch := make(chan provider.Event, chanCap+len(evs))
	for _, ev := range evs {
		ch <- ev
	}
	go a.pump(ctx, ch, tr, s)
	return ch, nil
}

// stream is one live /event connection; cancel ends it.
type stream struct {
	br     *bufio.Reader
	body   io.ReadCloser
	cancel context.CancelFunc
	beat   atomic.Pointer[func()] // called when bytes arrive, comments included; nil while unset
}

func (s *stream) close() { s.cancel(); s.body.Close() }

// open subscribes to /event and waits for server.connected, bounded by restTimeout.
func (a *Adapter) open(ctx context.Context) (*stream, error) {
	cctx, cancel := context.WithCancel(ctx)
	guard := time.AfterFunc(restTimeout, cancel)
	defer guard.Stop()
	body, err := a.backend().subscribe(cctx)
	if err != nil {
		cancel()
		return nil, err
	}
	s := &stream{body: body, cancel: cancel}
	s.br = bufio.NewReader(&liveReader{ReadCloser: body, beat: &s.beat})
	for {
		data, err := readFrame(s.br)
		if err != nil {
			s.close()
			return nil, fmt.Errorf("opencode: waiting for server.connected: %w", err)
		}
		if typ, _, _, _ := a.backend().decode(data); typ == "server.connected" {
			return s, nil
		}
	}
}

// attach opens a stream and then diffs the server state against tr: subscribe
// first, so nothing is lost in between, and frames buffered on the stream are
// deduped by the tracker. The tracker is untouched when the diff fails.
func (a *Adapter) attach(ctx context.Context, tr *tracker) (*stream, []provider.Event, error) {
	s, err := a.open(ctx)
	if err != nil {
		return nil, nil, err
	}
	evs, err := a.resync(ctx, tr, true)
	if err != nil {
		s.close()
		return nil, nil, err
	}
	return s, evs, nil
}

// pump forwards events until ctx is done, reconnecting after a lost or silent stream.
// The backoff attempt counter resets after every successful connect.
func (a *Adapter) pump(ctx context.Context, ch chan<- provider.Event, tr *tracker, s *stream) {
	defer a.c.tr.CloseIdleConnections()
	defer close(ch)
	for attempt := 0; ; {
		if s == nil {
			select {
			case <-time.After(a.backoff(attempt)):
			case <-ctx.Done():
				return
			}
			attempt++
			var evs []provider.Event
			var err error
			if s, evs, err = a.attach(ctx, tr); err != nil {
				continue // ctx done is caught by the select above
			}
			for _, ev := range evs {
				if !send(ctx, ch, ev) {
					s.close()
					return
				}
			}
		}
		attempt = 0
		if !a.serve(ctx, tr, ch, s) {
			return
		}
		s = nil
	}
}

// send delivers ev, or reports false when ctx is done first.
func send(ctx context.Context, ch chan<- provider.Event, ev provider.Event) bool {
	select {
	case ch <- ev:
		return true
	case <-ctx.Done():
		return false
	}
}

// coalesceMax bounds how long a frame that asked for a resync waits for the burst around
// it to drain, so continuous traffic cannot starve the resync.
const coalesceMax = 250 * time.Millisecond

// armSafety starts the safety deadline; f ends the stream.
func (a *Adapter) armSafety(f func()) stopper {
	if a.safetyTimer != nil {
		return a.safetyTimer(f)
	}
	return time.AfterFunc(safetyV2, f)
}

func (a *Adapter) clock() time.Time {
	if a.now != nil {
		return a.now()
	}
	return time.Now()
}

// serve forwards frames until the stream ends or goes silent for IdleTimeout; any bytes,
// heartbeat comments included, count as activity. A frame the backend flags makes the burst
// dirty and one resync runs once no complete data frame is left in the buffer (so the next
// read cannot block behind comments) or coalesceMax has passed. A failed resync reconnects.
// It returns false when ctx is done.
func (a *Adapter) serve(ctx context.Context, tr *tracker, ch chan<- provider.Event, s *stream) bool {
	defer s.close()
	be := a.backend()
	watchdog := time.AfterFunc(a.idle, s.cancel)
	defer watchdog.Stop()
	beat := func() { watchdog.Reset(a.idle) }
	s.beat.Store(&beat)
	// While a run-tracking backend has a busy session the stream gets a fixed deadline, not
	// moved by frames: a state change that sends no frame this adapter reads (a session deleted
	// mid-run, an unknown failure name) would otherwise leave the session busy for ever. At the
	// deadline the stream is dropped and the reconnect resyncs. Checked at the start, after every
	// frame and after every resync, stopped when nothing is busy and when serve ends.
	var safety stopper
	defer func() {
		if safety != nil {
			safety.Stop()
		}
	}()
	guard := func() {
		switch busy := a.runs && len(tr.busy) > 0; {
		case busy && safety == nil:
			safety = a.armSafety(s.cancel)
		case !busy && safety != nil:
			safety.Stop()
			safety = nil
		}
	}
	guard()
	var dirty bool
	var since time.Time
	for {
		data, err := readFrame(s.br)
		if err != nil {
			return ctx.Err() == nil
		}
		beat()
		typ, props, sid, resync := be.decode(data)
		if ev := tr.frame(typ, props); ev != nil {
			a.stamp(ctx, tr, ev)
			if !send(ctx, ch, *ev) {
				return false
			}
		}
		if resync && sid != "" {
			tr.touched[sid] = true
		}
		guard()
		if resync && !dirty {
			dirty, since = true, a.clock()
		}
		if !dirty || (dataFrameBuffered(s.br) && a.clock().Sub(since) < coalesceMax) {
			continue
		}
		s.beat.Store(nil)
		watchdog.Stop()
		evs, err := a.resync(ctx, tr, false)
		if err != nil {
			return ctx.Err() == nil
		}
		for _, ev := range evs {
			if !send(ctx, ch, ev) {
				return false
			}
		}
		dirty = false
		s.beat.Store(&beat)
		beat()
		guard()
	}
}

// resync reads the server's session statuses, the permissions of every active or
// permission-holding session and the newest-message errors of sessions that stopped being
// busy, and diffs them against tr. The tracker is untouched when any read fails. list
// refreshes the session -> project cache (attach); a burst resync leaves it to stamp.
func (a *Adapter) resync(ctx context.Context, tr *tracker, list bool) ([]provider.Event, error) {
	status, err := a.backend().status(ctx)
	if err != nil {
		return nil, err
	}
	// Non-nil even when empty: v2 reads a nil list as "every active session". A tracked
	// pending permission's session is asked too, so one that left the list reads as replied
	// only when its own session says so.
	sids := make([]string, 0, len(status)+len(tr.pending))
	for sid := range status {
		sids = append(sids, sid)
	}
	for _, sid := range tr.pending {
		sids = append(sids, sid)
	}
	slices.Sort(sids)
	perms, err := a.backend().permissions(ctx, slices.Compact(sids))
	if err != nil {
		return nil, err
	}
	// Only sessions that left busy since the last frame can have failed meanwhile; a
	// failed read fails the resync, never guesses a clean idle. A run-tracking backend also asks
	// the sessions its frames named and those holding a permission, to catch a run that began and
	// ended unseen. An active session (a permission wait included) is never a candidate.
	want := map[string]bool{}
	for sid := range tr.busy {
		want[sid] = true
	}
	if a.runs {
		for sid := range tr.touched {
			want[sid] = true
		}
		for _, sid := range tr.pending {
			want[sid] = true
		}
	}
	var cands []string
	for _, sid := range sortedKeys(want) {
		if s := status[sid].Type; s != "busy" && s != "retry" {
			cands = append(cands, sid)
		}
	}
	var failed map[string]json.RawMessage
	var ran map[string]string
	var gone []string
	if a.runs {
		failed, ran, gone, err = a.outcomes(ctx, tr, cands)
	} else {
		failed, err = a.SessionErrors(ctx, cands)
	}
	if err != nil {
		return nil, err
	}
	clear(tr.touched)
	// Best effort: attribution never fails a reconnect. A list that works starts a new
	// epoch (replaces the map); one that fails keeps the old map.
	if list {
		if ss, err := a.backend().sessions(ctx); err == nil {
			tr.projects = make(map[string]string, len(ss))
			for _, s := range ss {
				tr.projects[s.ID] = s.ProjectID
			}
		}
	}
	evs := tr.resync(perms, status, failed, ran, gone)
	for i := range evs {
		if list {
			evs[i].ProjectID = tr.projects[evs[i].SessionID] // cache only: the list was just read
		} else {
			a.stamp(ctx, tr, &evs[i]) // one list per unknown session at most, never per burst
		}
	}
	return evs, nil
}

// Waits before the bounded re-reads of a session whose run has not written its idle message yet.
var rereadWaits = [...]time.Duration{100 * time.Millisecond, 250 * time.Millisecond}

// outcomes reads the newest run of each candidate: failed holds the errors, ran the id of each
// finished run and gone the sessions the server no longer has. The idle message may land after
// the session leaves the active list (ordering is unverified), so a session the tracker expects
// to finish, whose newest message is not a new idle one, is read again after each of rereadWaits;
// still not there, it ends without an outcome rather than with a guess. Any other read error fails.
func (a *Adapter) outcomes(ctx context.Context, tr *tracker, cands []string) (failed map[string]json.RawMessage, ran map[string]string, gone []string, err error) {
	failed, ran = map[string]json.RawMessage{}, map[string]string{}
	for round := 0; len(cands) > 0; round++ {
		var again []string
		for _, sid := range cands {
			r, err := a.backend().lastRun(ctx, sid)
			if sessionGone(err) {
				gone = append(gone, sid)
				continue
			}
			if err != nil {
				return nil, nil, nil, err
			}
			prev, known := tr.ends[sid]
			if (r.ID == "" && (tr.busy[sid] || known)) || (r.ID == prev && tr.busy[sid]) {
				again = append(again, sid)
				continue
			}
			if r.ID == "" || r.ID == prev {
				continue
			}
			ran[sid] = r.ID
			if r.Err != nil {
				failed[sid] = r.Err
			}
		}
		if round == len(rereadWaits) || len(again) == 0 {
			break
		}
		if err := a.wait(ctx, rereadWaits[round]); err != nil {
			return nil, nil, nil, err
		}
		cands = again
	}
	return failed, ran, gone, nil
}

// wait sleeps for d, or until ctx is done.
func (a *Adapter) wait(ctx context.Context, d time.Duration) error {
	if a.sleep != nil {
		return a.sleep(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// stamp sets ev.ProjectID from the cache. A miss refetches GET /session once (bounded
// by restTimeout) and caches the answer, absent or failed as "": an unknown session
// costs one request per epoch and its events are delivered unstamped, never dropped.
func (a *Adapter) stamp(ctx context.Context, tr *tracker, ev *provider.Event) {
	if ev.SessionID == "" {
		return
	}
	if _, ok := tr.projects[ev.SessionID]; !ok {
		if ss, err := a.backend().sessions(ctx); err == nil {
			for _, s := range ss {
				tr.projects[s.ID] = s.ProjectID
			}
		}
		tr.projects[ev.SessionID] = tr.projects[ev.SessionID] // negative when still absent
	}
	ev.ProjectID = tr.projects[ev.SessionID]
}

const (
	minBackoff  = 250 * time.Millisecond
	maxBackoff  = 10 * time.Second
	idleDefault = 30 * time.Second // OpenCode heartbeats every 10s
)

// defaultBackoff doubles from 250ms up to 10s, plus up to 25% jitter (never above 10s).
func defaultBackoff(attempt int) time.Duration {
	d := maxBackoff
	if attempt < 6 {
		d = min(minBackoff<<attempt, maxBackoff)
	}
	return min(d+rand.N(d/4+1), maxBackoff)
}

func (a *Adapter) ReplyPermission(ctx context.Context, sid, pid string, r provider.Reply) error {
	return a.backend().reply(ctx, sid, pid, r)
}

func (a *Adapter) SendPrompt(ctx context.Context, sid, text string) error {
	return a.backend().prompt(ctx, sid, text)
}

// Abort aborts the session, then rejects every permission still pending for it so
// nothing stays blocked; a permission someone else resolved meanwhile is fine.
func (a *Adapter) Abort(ctx context.Context, sid string) error {
	if err := a.backend().interrupt(ctx, sid); err != nil {
		return err
	}
	perms, err := a.backend().permissions(ctx, []string{sid})
	if err != nil {
		return err
	}
	var errs []error
	for _, p := range perms {
		if p.SessionID != sid {
			continue
		}
		if err := a.backend().reply(ctx, sid, p.ID, provider.Reject); err != nil && !errors.Is(err, provider.ErrAlreadyResolved) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (a *Adapter) Sessions(ctx context.Context) ([]provider.Session, error) {
	return a.backend().sessions(ctx)
}

// UnresolvedPermissions reports the ids still pending on the server (GET /permission).
// A read that fails returns the error: an empty list would read as "everything is
// resolved", which is the one answer recovery must never guess.
func (a *Adapter) UnresolvedPermissions(ctx context.Context) ([]string, error) {
	perms, err := a.backend().permissions(ctx, nil) // nil: every session that can hold one
	if err != nil {
		return nil, err
	}
	ids := make([]string, len(perms))
	for i, p := range perms {
		ids[i] = p.ID
	}
	return ids, nil
}

// SessionStatusMap reports the sessions the server lists a status for
// (GET /session/status, which lists the non-idle ones). Sessions the server omits are
// left out rather than mapped to "idle": the caller's absent-means-idle rule needs the
// absence to survive this hop.
func (a *Adapter) SessionStatusMap(ctx context.Context) (map[string]string, error) {
	st, err := a.backend().status(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(st))
	for sid, s := range st {
		out[sid] = s.Type
	}
	return out, nil
}

// SessionErrors reports, per session, the error carried by its newest message when
// that is an assistant message. A session the server no longer knows (404) has no
// error; any other failed read returns the error rather than a guess.
func (a *Adapter) SessionErrors(ctx context.Context, sids []string) (map[string]json.RawMessage, error) {
	out := map[string]json.RawMessage{}
	for _, sid := range sids {
		r, err := a.backend().lastRun(ctx, sid)
		if errors.Is(err, errNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if r.Err != nil {
			out[sid] = r.Err
		}
	}
	return out, nil
}

// Messages lists a session's transcript through the backend.
func (a *Adapter) Messages(ctx context.Context, sid string, limit int) ([]provider.Message, error) {
	return a.backend().messages(ctx, sid, limit)
}

// CreateSessionWithRules creates a session with the given permission rules and returns its
// id (tests and the live check).
func (a *Adapter) CreateSessionWithRules(ctx context.Context, rules []Rule) (string, error) {
	return a.backend().createSession(ctx, "", rules)
}

// Session creation errors are fixed text: the client's would name the request path, which on
// 1.x carries the folder.
var (
	errCreate      = errors.New("opencode: creating the session failed")
	errFirstPrompt = errors.New("opencode: the first prompt failed")
)

// CreateSession creates a session bound to dir with the rule list the adapter always sends
// (empty: the server's own permission config applies), then sends prompt through the
// backend's prompt route. A session whose prompt failed is returned with errFirstPrompt.
func (a *Adapter) CreateSession(ctx context.Context, dir, prompt string) (string, error) {
	be := a.backend()
	id, err := be.createSession(ctx, dir, nil)
	if err != nil || id == "" {
		return "", errCreate
	}
	if err := be.prompt(ctx, id, prompt); err != nil {
		return id, errFirstPrompt
	}
	return id, nil
}

// Usage reads the session's provider-reported totals through the backend: OpenCode 2.x
// answers them, 1.x (and an adapter not yet connected) is ErrUnsupported without a request.
func (a *Adapter) Usage(ctx context.Context, sid string) (*provider.Usage, error) {
	return a.backend().usage(ctx, sid)
}

var _ provider.Provider = (*Adapter)(nil)

// tracker turns raw frames into deduped provider events. It is owned by a
// single goroutine and holds no lock.
type tracker struct {
	pending map[string]string // permission id -> session id
	busy    map[string]bool   // session id -> true while busy; idle deletes the key, so it never grows

	// projects is the session -> project cache of the current attach epoch. It is
	// read and replaced only by the pump goroutine (attach runs before it starts).
	projects map[string]string

	ends    map[string]string // session id -> id of the last finished run seen (v2 only)
	touched map[string]bool   // sessions named by frames that asked for a resync since the last one
}

func newTracker() *tracker {
	return &tracker{pending: map[string]string{}, busy: map[string]bool{}, projects: map[string]string{}, ends: map[string]string{}, touched: map[string]bool{}}
}

// data decodes one SSE frame and feeds it to frame.
func (t *tracker) data(s string) *provider.Event {
	typ, props := decode(s)
	return t.frame(typ, props)
}

// frame returns the provider event for one frame, or nil for noise, duplicates and
// anything outside the four provider types. Raw is properties verbatim.
func (t *tracker) frame(typ string, props json.RawMessage) *provider.Event {
	var p struct {
		ID        string
		SessionID string `json:"sessionID"`
		RequestID string `json:"requestID"`
		Status    struct{ Type string }
	}
	if json.Unmarshal(props, &p) != nil {
		return nil
	}
	ev := func(sid, pid string) *provider.Event {
		return &provider.Event{Type: typ, SessionID: sid, PermissionID: pid, Raw: props}
	}
	switch typ {
	case provider.PermissionAsked:
		if _, dup := t.pending[p.ID]; dup || p.ID == "" || p.SessionID == "" {
			return nil
		}
		t.pending[p.ID] = p.SessionID
		return ev(p.SessionID, p.ID)
	case provider.PermissionReplied:
		sid, ok := t.pending[p.RequestID]
		if !ok {
			return nil
		}
		delete(t.pending, p.RequestID)
		if p.SessionID != "" {
			sid = p.SessionID
		}
		return ev(sid, p.RequestID)
	case provider.SessionStatus:
		if p.SessionID == "" || (p.Status.Type != "busy" && p.Status.Type != "idle") { // retry is ignored
			return nil
		}
		if p.Status.Type == "idle" {
			delete(t.busy, p.SessionID) // a repeated idle is emitted again; advance ignores it
		} else if t.busy[p.SessionID] {
			return nil
		} else {
			t.busy[p.SessionID] = true
		}
		return ev(p.SessionID, "")
	case provider.SessionError:
		if p.SessionID == "" {
			return nil
		}
		return ev(p.SessionID, "")
	}
	return nil // session.idle duplicates session.status idle; everything else is noise
}

// resync diffs the server's current permissions and session statuses against what
// the tracker has seen and returns synthetic events: asked, replied, busy, idle, each
// group sorted. A session that was busy and is absent from status is idle; one in
// failed gets a synthetic session.error just before its idle, as a live abort would.
func (t *tracker) resync(perms []perm, status map[string]struct{ Type string }, failed map[string]json.RawMessage, ran map[string]string, gone []string) []provider.Event {
	var out []provider.Event
	synth := func(typ, sid, pid string, raw map[string]any) {
		raw["synthetic"] = true
		b, _ := json.Marshal(raw)
		out = append(out, provider.Event{Type: typ, SessionID: sid, PermissionID: pid, Raw: b})
	}
	now := map[string]string{}
	full := map[string]json.RawMessage{} // the request as the server sent it, when it kept it
	for _, p := range perms {
		now[p.ID] = p.SessionID
		full[p.ID] = p.Raw
	}
	for _, id := range sortedKeys(now) {
		if _, known := t.pending[id]; !known {
			t.pending[id] = now[id]
			synth(provider.PermissionAsked, now[id], id, askedRaw(id, now[id], full[id]))
		}
	}
	for _, id := range sortedKeys(t.pending) {
		if _, still := now[id]; !still {
			sid := t.pending[id]
			delete(t.pending, id)
			synth(provider.PermissionReplied, sid, id, map[string]any{"requestID": id, "sessionID": sid})
		}
	}
	sids := map[string]bool{}
	for sid := range t.busy {
		sids[sid] = true
	}
	for sid := range status {
		sids[sid] = true
	}
	ended := map[string]bool{}                 // sessions the busy diff just closed
	for _, want := range []bool{true, false} { // busy group, then idle group
		for _, sid := range sortedKeys(sids) {
			s := status[sid].Type
			isBusy := s == "busy" || s == "retry"
			if isBusy == want && t.busy[sid] != want {
				if e := failed[sid]; !want && e != nil {
					synth(provider.SessionError, sid, "", map[string]any{"sessionID": sid, "error": e})
				}
				if want {
					t.busy[sid] = true
				} else {
					delete(t.busy, sid)
					ended[sid] = true
				}
				typ := map[bool]string{true: "busy", false: "idle"}[want]
				synth(provider.SessionStatus, sid, "", map[string]any{"sessionID": sid, "status": map[string]string{"type": typ}})
			}
		}
	}
	for _, sid := range gone {
		delete(t.ends, sid)
	}
	// Finished runs (v2): the busy diff already reported a run it saw end, so its id is only
	// recorded. A session seen for the first time is seeded silently; a known one with a new run id
	// ran unobserved, so the run is reported as busy, its error if any, idle. A still-busy
	// session has not finished.
	for _, sid := range sortedKeys(ran) {
		id, prev := ran[sid], t.ends[sid]
		_, known := t.ends[sid]
		switch {
		case id == "" || t.busy[sid]:
		case ended[sid] || !known:
			t.ends[sid] = id
		case id != prev:
			t.ends[sid] = id
			synth(provider.SessionStatus, sid, "", map[string]any{"sessionID": sid, "status": map[string]string{"type": "busy"}})
			if e := failed[sid]; e != nil {
				synth(provider.SessionError, sid, "", map[string]any{"sessionID": sid, "error": e})
			}
			synth(provider.SessionStatus, sid, "", map[string]any{"sessionID": sid, "status": map[string]string{"type": "idle"}})
		}
	}
	return out
}

// askedRaw is the body of a synthetic asked event: the full request the server kept, so the
// human sees what is being asked, or only the ids when it kept none (v1). A request that is not
// a JSON object falls back to the ids.
func askedRaw(id, sid string, full json.RawMessage) map[string]any {
	var m map[string]any
	if len(full) > 0 && json.Unmarshal(full, &m) == nil && m != nil {
		return m
	}
	return map[string]any{"id": id, "sessionID": sid}
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// stopper is the part of a timer the serve loop needs.
type stopper interface{ Stop() bool }

// safetyV2 bounds how long a v2 stream may carry a busy session without a reconnect.
const safetyV2 = 5 * time.Minute
