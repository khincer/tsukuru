// Package opencode is the OpenCode >= 1.18.33 HTTP/SSE implementation of provider.Provider.
package opencode

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"tsukuru/node/internal/provider"
)

// MinVersion is the oldest OpenCode whose /event and permission API this adapter targets.
const MinVersion = "1.18.33"

const chanCap = 256

// Config holds the connection settings. The password is unexported and redacted
// from every formatted rendering.
type Config struct {
	URL      string
	password string
}

func NewConfig(url, password string) Config { return Config{URL: url, password: password} }

func (c Config) String() string   { return "opencode.Config{URL:" + c.URL + ", password:***}" }
func (c Config) GoString() string { return c.String() }
func (c Config) LogValue() slog.Value {
	return slog.GroupValue(slog.String("url", c.URL), slog.String("password", "***"))
}

// Adapter is the OpenCode provider. Errors never include the password.
type Adapter struct {
	c *client

	mu      sync.Mutex
	started bool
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
	return &Adapter{c: newClient(strings.TrimRight(cfg.URL, "/"), cfg.password)}, nil
}

func loopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// versionOK reports whether v is a strict x.y.z version >= MinVersion.
func versionOK(v string) bool {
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
	min, _ := parse(MinVersion)
	return ok && slices.Compare(got[:], min[:]) >= 0
}

// Connect runs the health and version gate, subscribes to /event, waits for
// server.connected and only then returns the channel. It is callable once.
// The stream goroutine closes the channel when ctx is done or the stream ends.
func (a *Adapter) Connect(ctx context.Context) (<-chan provider.Event, error) {
	a.mu.Lock()
	again := a.started
	a.started = true
	a.mu.Unlock()
	if again {
		return nil, errors.New("opencode: Connect already called")
	}
	h, err := a.c.Health(ctx)
	switch {
	case err != nil:
		return nil, err
	case !h.Healthy:
		return nil, errors.New("opencode: server reports unhealthy")
	case !versionOK(h.Version):
		return nil, fmt.Errorf("opencode: server version %q is not supported, minimum is %s", h.Version, MinVersion)
	}

	sctx, cancel := context.WithCancel(ctx)
	body, err := a.c.subscribe(sctx)
	if err != nil {
		cancel()
		return nil, err
	}
	br := bufio.NewReader(body)
	guard := time.AfterFunc(restTimeout, cancel) // bounds the wait for server.connected
	tr := newTracker()
	for {
		data, err := readFrame(br)
		if err != nil {
			guard.Stop()
			cancel()
			body.Close()
			return nil, fmt.Errorf("opencode: waiting for server.connected: %w", err)
		}
		if typ, _ := decode(data); typ == "server.connected" {
			break
		}
	}
	guard.Stop()

	ch := make(chan provider.Event, chanCap)
	go func() {
		defer a.c.tr.CloseIdleConnections()
		defer close(ch)
		defer body.Close()
		defer cancel()
		for { // ponytail: no reconnect yet, a lost stream closes the channel
			data, err := readFrame(br)
			if err != nil {
				return
			}
			if ev := tr.data(data); ev != nil {
				select {
				case ch <- *ev:
				case <-sctx.Done():
					return
				}
			}
		}
	}()
	return ch, nil
}

func (a *Adapter) ReplyPermission(ctx context.Context, sid, pid string, r provider.Reply) error {
	return a.c.ReplyPermission(ctx, sid, pid, r)
}

func (a *Adapter) SendPrompt(ctx context.Context, sid, text string) error {
	return a.c.SendPrompt(ctx, sid, text)
}

func (a *Adapter) Abort(ctx context.Context, sid string) error { return a.c.Abort(ctx, sid) }

// CreateSession creates a session with the given permission rules and returns its id.
func (a *Adapter) CreateSession(ctx context.Context, rules []Rule) (string, error) {
	return a.c.CreateSession(ctx, rules)
}

var _ provider.Provider = (*Adapter)(nil)

// decode unwraps a plain {type,properties} or wrapped {payload:{type,properties}} frame.
func decode(data string) (typ string, props json.RawMessage) {
	var f struct {
		Type       string
		Properties json.RawMessage
		Payload    *struct {
			Type       string
			Properties json.RawMessage
		}
	}
	if json.Unmarshal([]byte(data), &f) != nil {
		return "", nil
	}
	if f.Payload != nil {
		return f.Payload.Type, f.Payload.Properties
	}
	return f.Type, f.Properties
}

// perm is one entry of GET /permission.
type perm struct {
	ID        string `json:"id"`
	SessionID string `json:"sessionID"`
}

// tracker turns raw frames into deduped provider events. It is owned by a
// single goroutine and holds no lock.
type tracker struct {
	pending map[string]string // permission id -> session id
	busy    map[string]bool   // session id -> busy; a present key means a status was seen
}

func newTracker() *tracker {
	return &tracker{pending: map[string]string{}, busy: map[string]bool{}}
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
		isBusy := p.Status.Type == "busy"
		if prev, seen := t.busy[p.SessionID]; seen && prev == isBusy {
			return nil
		}
		t.busy[p.SessionID] = isBusy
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
// group sorted. A session that was busy and is absent from status is idle.
func (t *tracker) resync(perms []perm, status map[string]struct{ Type string }) []provider.Event {
	var out []provider.Event
	synth := func(typ, sid, pid string, raw map[string]any) {
		raw["synthetic"] = true
		b, _ := json.Marshal(raw)
		out = append(out, provider.Event{Type: typ, SessionID: sid, PermissionID: pid, Raw: b})
	}
	now := map[string]string{}
	for _, p := range perms {
		now[p.ID] = p.SessionID
	}
	for _, id := range sortedKeys(now) {
		if _, known := t.pending[id]; !known {
			t.pending[id] = now[id]
			synth(provider.PermissionAsked, now[id], id, map[string]any{"id": id, "sessionID": now[id]})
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
	for _, want := range []bool{true, false} { // busy group, then idle group
		for _, sid := range sortedKeys(sids) {
			s := status[sid].Type
			isBusy := s == "busy" || s == "retry"
			prev, seen := t.busy[sid]
			if isBusy == want && (seen && prev != want || !seen && want) {
				t.busy[sid] = want
				typ := map[bool]string{true: "busy", false: "idle"}[want]
				synth(provider.SessionStatus, sid, "", map[string]any{"sessionID": sid, "status": map[string]string{"type": typ}})
			}
		}
	}
	return out
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
