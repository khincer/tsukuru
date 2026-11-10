package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"tsukuru/node/internal/commands"
	"tsukuru/node/internal/events"
	"tsukuru/node/internal/folders"
	"tsukuru/node/internal/procattr"
	"tsukuru/node/internal/provider"
)

const (
	prefix       = "/api/v1"
	maxBody      = 64 << 10 // POST bodies
	defaultLimit = 500      // GET /events page size
	maxLimit     = 1000
)

type handlers struct {
	svc *commands.Service
	st  *events.Store
	p   provider.Provider
	log *slog.Logger

	creds  *Creds // nil: static token only, no exchange route
	public string // Config.PublicOrigin: the only base a phone can reach for a pair link

	nodeID, version, provider string
	started                   time.Time // process start, fixed at construction

	sem          chan struct{}   // WS connection slots
	wg           *sync.WaitGroup // the Server's: WS handlers Shutdown does not track
	origins      []string        // the library's origin patterns
	writeTimeout time.Duration
	ping         time.Duration

	fsg *folders.Gate // bounds the disk reads of the browse routes
}

// New builds the REST and WS API over the service, the store and the provider.
func New(c Config, svc *commands.Service, st *events.Store, p provider.Provider) *Server {
	if c.Log == nil {
		c.Log = slog.New(slog.DiscardHandler)
	}
	h := newHandlers(c, svc, st, p)
	m := newMux()
	route(m, "GET", prefix+"/node", h.node)
	nc := nodeConfigOf(c)
	route(m, "GET", prefix+"/node/config", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, nc) })
	route(m, "GET", prefix+"/ws", h.ws)
	route(m, "GET", prefix+"/approvals", h.approvals)
	route(m, "POST", prefix+"/approvals/{permission_id}/reply", h.reply)
	route(m, "GET", prefix+"/providers", h.providers)
	route(m, "GET", prefix+"/sessions", h.sessions)
	route(m, "GET", prefix+"/sessions/{session_id}/commands", h.sessionCommands)
	route(m, "GET", prefix+"/sessions/{session_id}/messages", h.messages)
	route(m, "GET", prefix+"/sessions/{session_id}/usage", h.usage)
	routes(m, prefix+"/projects", map[string]http.HandlerFunc{"GET": h.listProjects, "POST": h.createProject})
	routes(m, prefix+"/projects/{project_id}", map[string]http.HandlerFunc{"PATCH": h.renameProject, "DELETE": h.deleteProject})
	routeBeside(m, "GET", prefix+"/projects/suggestions", h.suggestions, "POST", "PUT", "PATCH", "DELETE")
	routes(m, prefix+"/projects/{project_id}/sessions", map[string]http.HandlerFunc{"GET": h.projectSessions, "POST": h.createSession})
	route(m, "GET", prefix+"/projects/{project_id}/commands", h.projectCommands)
	route(m, "GET", prefix+"/projects/{project_id}/repo", h.projectRepo)
	route(m, "GET", prefix+"/events", h.eventsPage)
	route(m, "GET", prefix+"/commands/{command_id}", h.command)
	route(m, "POST", prefix+"/sessions/{session_id}/prompt", h.prompt)
	route(m, "POST", prefix+"/sessions/{session_id}/abort", h.abort)
	route(m, "GET", prefix+"/git/status", h.gitStatus)
	route(m, "GET", prefix+"/fs/dirs", h.dirs)
	if h.creds != nil { // the carve-out in auth exists only together with this route
		route(m, "POST", prefix+"/auth/exchange", h.exchange)
		route(m, "POST", prefix+"/auth/pairing-code", h.pairingCode)
		route(m, "GET", prefix+"/auth/devices", h.devices)
		route(m, "DELETE", prefix+"/auth/devices/{id}", h.revoke)
		routes(m, prefix+"/auth/push-token", map[string]http.HandlerFunc{"PUT": h.putPushToken, "DELETE": h.deletePushToken})
	}
	s := newServer(c, m)
	h.wg = &s.wg
	return s
}

// newHandlers applies the WS defaults: 16 connections, a 10s write timeout and a 25s
// ping. It is separate from New because the Server does not expose the handlers.
func newHandlers(c Config, svc *commands.Service, st *events.Store, p provider.Provider) *handlers {
	return &handlers{svc: svc, st: st, p: p, log: c.Log, creds: c.Creds, public: c.PublicOrigin,
		nodeID: c.NodeID, version: c.Version, provider: c.ProviderName, started: c.StartedAt,
		sem:          make(chan struct{}, cmp.Or(c.MaxConns, 16)),
		origins:      originPatterns(c),
		writeTimeout: cmp.Or(c.WriteTimeout, 10*time.Second),
		ping:         cmp.Or(c.PingInterval, 25*time.Second),
		fsg:          folders.NewGate(fsSlots, fsTimeout)}
}

// node reports who this Node is and which provider it runs: the identity, the provider
// name and its capabilities. Nothing else (never the pid, the lease or a backend version).
func (h *handlers) node(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]any{
		"node_id": h.nodeID, "version": h.version, "started_at": h.started.UTC().Format(time.RFC3339),
		"provider": map[string]any{"name": h.provider, "capabilities": h.p.Capabilities()},
	})
}

// nodeConfig is what GET /node/config reports: a fixed allowlist of non-secret settings the
// Node was started with, never a dump of the environment. A secret appears at most as a
// boolean saying it is set. It is built once: configuration never changes while serving.
type nodeConfig struct {
	ListenAddr           string   `json:"listen_addr"`
	PublicURL            *string  `json:"public_url"`
	AllowedOrigins       []string `json:"allowed_origins"`
	StaticToken          bool     `json:"static_token"`
	WebClient            string   `json:"web_client"`
	ClaudePermissionMode *string  `json:"claude_permission_mode"`
	OpenCodeURL          *string  `json:"opencode_url"`
}

func nodeConfigOf(c Config) nodeConfig {
	nc := nodeConfig{
		ListenAddr: c.ListenAddr, AllowedOrigins: append([]string{}, c.ExtraOrigins...),
		StaticToken: c.Token != "", WebClient: "none",
	}
	if c.PublicOrigin != "" {
		nc.PublicURL = &c.PublicOrigin
	}
	if c.Web != nil {
		nc.WebClient = "directory"
		if c.WebEmbedded {
			nc.WebClient = "embedded"
		}
	}
	// Every configured provider's setting, not only the first available one's: which of them
	// came up first must not hide the other's.
	if slices.Contains(c.Members, "claude") && c.ClaudePermissionMode != "" {
		nc.ClaudePermissionMode = &c.ClaudePermissionMode
	}
	if slices.Contains(c.Members, "opencode") {
		nc.OpenCodeURL = originOf(c.OpenCodeURL)
	}
	return nc
}

// originOf reduces an http(s) URL to scheme://host: userinfo, path, query and fragment can
// carry a credential. Anything else is nil, never the raw value.
func originOf(raw string) *string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil
	}
	o := u.Scheme + "://" + u.Host
	return &o
}

// pairingCode mints a fresh bootstrap code on behalf of an already-authenticated caller, so a
// paired device can show it to a phone as a QR image. The new code replaces the live one. It
// joins the scrub list before the response is written (the order pairLoop keeps), and it is
// never logged: nothing here can fail after the mint. pair_url exists only with a public
// origin, because a phone cannot reach the loopback address.
func (h *handlers) pairingCode(w http.ResponseWriter, r *http.Request) {
	code, exp := h.creds.mint()
	h.svc.AddSecret(code)
	var pairURL *string
	if h.public != "" {
		u := h.public + "/#code=" + code
		pairURL = &u
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 201, struct {
		Code      string  `json:"code"`
		ExpiresAt string  `json:"expires_at"`
		PairURL   *string `json:"pair_url"`
	}{code, exp.UTC().Format(time.RFC3339), pairURL})
}

// exchange trades the bootstrap code for a device credential. It decodes its own body (1 KiB, 400
// on any defect) instead of readJSON, and no refused request touches the code.
func (h *handlers) exchange(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Code string  `json:"code"`
		Name *string `json:"name"`
	}
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10))
	d.DisallowUnknownFields()
	err := d.Decode(&b)
	if err == nil {
		if _, err = d.Token(); err == io.EOF {
			err = nil
		} else if err == nil {
			err = errors.New("trailing data after the JSON value")
		}
	}
	name := "Browser"
	if b.Name != nil {
		name = strings.TrimSpace(*b.Name)
		if n := utf8.RuneCountInString(name); n < 1 || n > 64 {
			err = errors.New("name must be 1 to 64 characters")
		}
	}
	if err != nil {
		writeErr(w, 400, "bad_request", "invalid request body")
		return
	}
	id, cred, ok, err := h.creds.exchange(r.Context(), b.Code, name)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	if !ok { // wrong, expired, used and cap-killed codes are the same response
		writeErr(w, 401, "invalid_code", "invalid pairing code")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 201, struct {
		ID         string `json:"id"`
		Name       string `json:"name"`
		Credential string `json:"credential"`
	}{id, name, cred})
}

// devices lists every credential, revoked ones included, as an explicit view (never the hash).
func (h *handlers) devices(w http.ResponseWriter, r *http.Request) {
	rows, err := h.creds.st.ListCredentials(r.Context())
	if err != nil {
		h.fail(w, r, err)
		return
	}
	type device struct {
		ID         string  `json:"id"`
		Name       string  `json:"name"`
		CreatedAt  string  `json:"created_at"`
		LastUsedAt *string `json:"last_used_at"`
		RevokedAt  *string `json:"revoked_at"`
		Current    bool    `json:"current"`
		Push       bool    `json:"push"` // whether a push token is registered; never the token
	}
	ts := func(t *time.Time) *string {
		if t == nil {
			return nil
		}
		s := t.UTC().Format(time.RFC3339)
		return &s
	}
	cur, out := credID(r.Context()), make([]device, 0, len(rows))
	for _, c := range rows {
		out = append(out, device{c.ID, c.Name, c.CreatedAt.UTC().Format(time.RFC3339), ts(c.LastUsedAt), ts(c.RevokedAt), cur != "" && c.ID == cur, c.HasPush})
	}
	writeJSON(w, 200, out)
}

// revoke signs a device out: 204 (also when already revoked), 404 for an unknown id. A
// credential may revoke itself.
func (h *handlers) revoke(w http.ResponseWriter, r *http.Request) {
	found, err := h.creds.revoke(r.Context(), r.PathValue("id"))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	if !found {
		writeErr(w, 404, "not_found", "no such device")
		return
	}
	w.WriteHeader(204)
}

// pushTokenRe is the shape of an Expo push token. It also keeps the stored value free of
// anything a URL, a log line or a JSON string would need escaping for.
var pushTokenRe = regexp.MustCompile(`^Expo(?:nent)?PushToken\[[A-Za-z0-9_-]{1,200}\]$`)

// putPushToken registers the push token of the calling device credential, replacing its
// earlier one. The static token has no credential to bind it to (403). A malformed token is
// a 400 whose message never echoes it, and the token is never logged.
func (h *handlers) putPushToken(w http.ResponseWriter, r *http.Request) {
	id := credID(r.Context())
	if id == "" {
		writeErr(w, 403, "credential_required", "a device credential is required")
		return
	}
	var b struct {
		Token string `json:"token"`
	}
	if !readJSON(w, r, &b) {
		return
	}
	if !pushTokenRe.MatchString(b.Token) {
		writeErr(w, 400, "bad_request", "invalid push token")
		return
	}
	if err := h.creds.st.PutPushToken(r.Context(), id, b.Token); err != nil {
		h.fail(w, r, err)
		return
	}
	w.WriteHeader(204)
}

// deletePushToken unregisters the calling credential's push token; 204 even when none is set.
func (h *handlers) deletePushToken(w http.ResponseWriter, r *http.Request) {
	id := credID(r.Context())
	if id == "" {
		writeErr(w, 403, "credential_required", "a device credential is required")
		return
	}
	if err := h.creds.st.DeletePushToken(r.Context(), id); err != nil {
		h.fail(w, r, err)
		return
	}
	w.WriteHeader(204)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

// fail maps an error to the envelope. Unknown permission is 404, a reused idempotency key 422, a
// failed provider call 502, anything else 500 with no detail (the cause goes to the log only).
func (h *handlers) fail(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, commands.ErrUnknownPermission) {
		writeErr(w, 404, "unknown_permission", "unknown permission")
		return
	}
	if errors.Is(err, commands.ErrIdempotencyConflict) { // fixed text: never the key or the parameters
		writeErr(w, 422, "idempotency_key_reused", "idempotency key already used for a different request")
		return
	}
	h.log.Error("request failed", "method", r.Method, "path", r.URL.Path, "err", err)
	if errors.Is(err, commands.ErrProvider) {
		writeErr(w, 502, "provider_error", "provider call failed")
		return
	}
	writeErr(w, 500, "internal", "internal error")
}

// readJSON decodes the single JSON value of a POST body into v: application/json only,
// at most maxBody bytes, no unknown fields, no trailing data. It writes the error itself.
func readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/json" {
		writeErr(w, 415, "unsupported_media_type", "Content-Type must be application/json")
		return false
	}
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	d.DisallowUnknownFields()
	err := d.Decode(v)
	if err == nil {
		if _, err = d.Token(); err == io.EOF { // reading to EOF also lets the server notice a vanished client
			return true
		} else if err == nil {
			err = errors.New("trailing data after the JSON value")
		}
	}
	var tooBig *http.MaxBytesError
	if errors.As(err, &tooBig) {
		writeErr(w, 413, "payload_too_large", "request body over 64 KiB")
	} else {
		writeErr(w, 400, "bad_request", "invalid request body") // never the decoder text: it names Go types
	}
	return false
}

// idemKey reads the optional Idempotency-Key header. Absent is "" (keyless). Exactly one value of
// 1-255 visible ASCII bytes (0x21-0x7E, no trimming) is the key, verbatim; anything else is a 400
// whose fixed message never echoes it. It writes the error itself.
func idemKey(w http.ResponseWriter, r *http.Request) (string, bool) {
	vs := r.Header.Values("Idempotency-Key")
	if len(vs) == 0 {
		return "", true
	}
	ok := len(vs) == 1 && len(vs[0]) >= 1 && len(vs[0]) <= 255
	for i := 0; ok && i < len(vs[0]); i++ {
		ok = vs[0][i] >= '!' && vs[0][i] <= '~'
	}
	if !ok {
		writeErr(w, 400, "bad_request", "Idempotency-Key must be one value of 1 to 255 visible ASCII characters")
		return "", false
	}
	return vs[0], true
}

// intParam reads an optional integer query parameter >= lo.
func intParam(q url.Values, name string, def, lo int64) (int64, error) {
	if !q.Has(name) {
		return def, nil
	}
	n, err := strconv.ParseInt(q.Get(name), 10, 64)
	if err != nil || n < lo {
		return 0, fmt.Errorf("%s must be an integer >= %d", name, lo)
	}
	return n, nil
}

// detached returns a context that outlives the client: a closed tab must not strand a
// command in DISPATCHED. It has no deadline of its own; the service bounds each provider
// call (commands.Service.ProviderTimeout) once it holds its lock.
func detached(r *http.Request) context.Context { return context.WithoutCancel(r.Context()) }

func (h *handlers) approvals(w http.ResponseWriter, r *http.Request) {
	if q := r.URL.Query(); q.Has("state") && q.Get("state") != "pending" {
		writeErr(w, 400, "bad_request", "state must be pending")
		return
	}
	ctx := r.Context()
	asOf, pending, err := h.st.Pending(ctx)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	ps, err := h.st.Projects(ctx)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	// An approval is never hidden: when the listing fails, every one is served with project
	// null (the inbox's "Other folders") rather than the request failing.
	ss, err := h.p.Sessions(ctx)
	if err != nil {
		h.log.Warn("approvals: listing sessions failed") // fixed text: err may carry a URL
		ss = nil
	}
	of := membership(rootsOf(ps), ss)
	type view struct {
		events.Approval
		Project *string `json:"project"`
	}
	out := make([]view, len(pending))
	for i, a := range pending {
		out[i] = view{a, projectOf(of, a.SessionID)}
	}
	writeJSON(w, 200, struct {
		AsOf      int64  `json:"as_of_seq"`
		Approvals []view `json:"approvals"`
	}{asOf, out})
}

func (h *handlers) reply(w http.ResponseWriter, r *http.Request) {
	key, ok := idemKey(w, r)
	if !ok {
		return
	}
	var b struct {
		Reply provider.Reply `json:"reply"`
	}
	if !readJSON(w, r, &b) {
		return
	}
	if b.Reply != provider.Once && b.Reply != provider.Reject {
		writeErr(w, 400, "bad_request", "reply must be once or reject")
		return
	}
	ctx := detached(r)
	id, replayed, err := h.svc.ApproveKeyed(ctx, key, r.PathValue("permission_id"), b.Reply)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	// the state at response time: the winner is typically ACKNOWLEDGED, SUCCEEDED shows up later on the stream
	last, ok, err := h.st.Latest(ctx, id)
	if err == nil && !ok {
		err = errors.New("api: command has no transition")
	}
	var p struct{ State, Reason string }
	if err == nil {
		err = json.Unmarshal(last.Payload, &p)
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	markReplayed(w, replayed)
	writeJSON(w, 200, struct {
		CommandID string `json:"command_id"`
		State     string `json:"state"`
		Reason    string `json:"reason,omitempty"`
	}{id, p.State, p.Reason})
}

// statuser is what GET /providers reads; the Router is one.
type statuser interface{ Statuses() []provider.Status }

// providers reports every configured provider's connection state in its configured order.
// A provider that is not a Router has no members to report, so the list is empty.
func (h *handlers) providers(w http.ResponseWriter, r *http.Request) {
	out := []provider.Status{}
	if s, ok := h.p.(statuser); ok {
		out = append(out, s.Statuses()...)
	}
	writeJSON(w, 200, struct {
		Providers []provider.Status `json:"providers"`
	}{out})
}

func (h *handlers) sessions(w http.ResponseWriter, r *http.Request) {
	h.writeSessions(w, r, "")
}

func (h *handlers) eventsPage(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	from, err := intParam(q, "from_seq", 0, 0)
	limit, err2 := intParam(q, "limit", defaultLimit, 1) // 0 would mean unbounded to the store
	var err3 error
	if q.Has("correlation_id") && q.Get("correlation_id") == "" {
		err3 = errors.New("correlation_id must not be empty")
	}
	if err = errors.Join(err, err2, err3); err != nil {
		writeErr(w, 400, "bad_request", err.Error())
		return
	}
	var evs []events.Event
	n := int(min(limit, maxLimit))
	if q.Has("correlation_id") { // same paging and cap as the unfiltered page
		evs, err = h.st.ByCorrelation(r.Context(), q.Get("correlation_id"), from, n)
	} else {
		evs, err = h.st.ReadN(r.Context(), from, n)
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	head, err := h.st.Head(r.Context()) // after the page, so as_of_seq >= every returned seq
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, 200, struct {
		Events []events.Event `json:"events"`
		AsOf   int64          `json:"as_of_seq"`
	}{evs, head})
}

// commandID is what Approve generates ("cmd-" and lowercase hex). Anything else is answered
// before the store is asked.
var commandID = regexp.MustCompile(`^cmd-[0-9a-f]+$`)

// command answers one command's trace: its view, its own rows and the rows they cite. A
// malformed id, an operation id and an unknown command share one 404 body (no id echoed).
func (h *handlers) command(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("command_id")
	if !commandID.MatchString(id) {
		writeErr(w, 404, "unknown_command", "unknown command")
		return
	}
	rows, causes, err := h.st.CommandTrace(r.Context(), id)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	if len(rows) == 0 {
		writeErr(w, 404, "unknown_command", "unknown command")
		return
	}
	v, err := commands.ViewOf(rows)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, 200, struct {
		Command  commands.View  `json:"command"`
		Events   []events.Event `json:"events"`
		CausedBy []events.Event `json:"caused_by"`
	}{v, rows, causes})
}

// maxSessionCommands caps one command list. Every transition appends a row, so a long run holds
// thousands of commands and an uncapped list is not a list a human reads.
// ponytail: a flat cap on commands; page from a cursor if a real scope ever needs one.
const maxSessionCommands = 1000

// sessionCommands lists every command of a session, each rebuilt from its own COMPLETE group of
// transition rows, in creation order. It only reads rows the log already holds, so it appends
// nothing and never advances as_of_seq. A session the log has never seen is 404; a session with
// no commands is 200 and an empty array.
func (h *handlers) sessionCommands(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sid := r.PathValue("session_id")
	known, err := h.st.SessionKnown(ctx, sid)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	if !known {
		writeErr(w, 404, "not_found", "no such session")
		return
	}
	rows, err := h.st.SessionTransitions(ctx, sid)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	h.writeCommandList(w, r, rows)
}

// projectCommands is sessionCommands for a registered project: the same envelope, the same cap and
// the same complete-group rebuild, across every session that belongs to the project now, in
// creation order. History is found through membership, never through the project_id a provider
// stamped on old rows. An unregistered id is 404; a project with no commands is 200 and an empty
// array.
func (h *handlers) projectCommands(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	pid := r.PathValue("project_id")
	_, found, err := h.st.Project(ctx, pid)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	if !found {
		writeErr(w, 404, "unknown_project", "no such project")
		return
	}
	ps, err := h.st.Projects(ctx)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	ss, err := h.listSessions(ctx)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	var members []string
	for sid, p := range membership(rootsOf(ps), ss) {
		if p == pid {
			members = append(members, sid)
		}
	}
	rows, err := h.st.SessionsTransitions(ctx, members)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	h.writeCommandList(w, r, rows)
}

// writeCommandList renders one command list from rows already scoped to a session or a project:
// every command rebuilt from its own COMPLETE group of transition rows, in creation order, capped
// at maxSessionCommands with truncated saying so. It reads only, so as_of_seq cannot move.
func (h *handlers) writeCommandList(w http.ResponseWriter, r *http.Request, rows []events.Event) {
	groups := groupByCorrelation(rows)
	views := make([]commands.View, 0, min(len(groups), maxSessionCommands))
	for i, g := range groups {
		if i == maxSessionCommands {
			break
		}
		v, err := commands.ViewOf(g)
		if err != nil {
			h.fail(w, r, err)
			return
		}
		views = append(views, v)
	}
	head, err := h.st.Head(r.Context())
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, 200, struct {
		AsOf      int64           `json:"as_of_seq"`
		Commands  []commands.View `json:"commands"`
		Truncated bool            `json:"truncated"`
	}{head, views, len(views) < len(groups)})
}

// groupByCorrelation splits rows ascending by seq into one group per correlation id, each
// ascending and in first-seen order, so commands keep the order they were created in. It does
// not touch a database and is shared with the project-wide list.
func groupByCorrelation(rows []events.Event) [][]events.Event {
	groups := map[string][]events.Event{}
	var order []string
	for _, e := range rows {
		if _, ok := groups[e.CorrelationID]; !ok {
			order = append(order, e.CorrelationID)
		}
		groups[e.CorrelationID] = append(groups[e.CorrelationID], e)
	}
	out := make([][]events.Event, len(order))
	for i, id := range order {
		out[i] = groups[id]
	}
	return out
}

// markReplayed flags a replay; it must run before anything is written (a replayed provider failure
// is replayed too, and its 502 carries the header).
func markReplayed(w http.ResponseWriter, again bool) {
	if again {
		w.Header().Set("Idempotency-Replayed", "true")
	}
}

func (h *handlers) prompt(w http.ResponseWriter, r *http.Request) {
	key, ok := idemKey(w, r)
	if !ok {
		return
	}
	var b struct {
		Text string `json:"text"`
	}
	if !readJSON(w, r, &b) {
		return
	}
	if b.Text == "" {
		writeErr(w, 400, "bad_request", "text must not be empty")
		return
	}
	_, again, err := h.svc.PromptKeyed(detached(r), key, r.PathValue("session_id"), b.Text)
	markReplayed(w, again)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

func (h *handlers) abort(w http.ResponseWriter, r *http.Request) {
	key, ok := idemKey(w, r)
	if !ok {
		return
	}
	if !readJSON(w, r, &struct{}{}) {
		return
	}
	_, again, err := h.svc.AbortKeyed(detached(r), key, r.PathValue("session_id"))
	markReplayed(w, again)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// --- /git/status ---------------------------------------------------------------------------------

const (
	maxDiffLines = 500 // a diff past this is cut for the operator, not for the browser
	maxDiffBytes = 50 << 10
)

// changedFile is one porcelain entry. Path is repository-root-relative on purpose: an absolute path
// would publish the operator's directory layout in a response the token already guards.
type changedFile struct {
	Path   string `json:"path"`
	Status string `json:"status"`
}

// gitStatusView is the read-only working tree of one session. Status is the raw porcelain output,
// kept verbatim so nothing the parsed list misses is lost; Files is the convenience view of it.
type gitStatusView struct {
	Status     string        `json:"status"`
	Files      []changedFile `json:"files"`
	DiffStat   string        `json:"diff_stat"`
	Diff       string        `json:"diff"`
	Truncated  bool          `json:"truncated"`
	NotGitRepo bool          `json:"not_git_repo"`
}

// gitStatus reports what a session's work tree looks like. It only ever runs read-only git
// plumbing, so there is nothing here to approve and nothing an attacker could ask it to write.
func (h *handlers) gitStatus(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.URL.Query().Get("session_id"))
	if id == "" {
		writeErr(w, 400, "bad_request", "session_id must not be empty")
		return
	}
	ss, err := h.p.Sessions(r.Context())
	if err != nil {
		h.fail(w, r, fmt.Errorf("%w: %w", commands.ErrProvider, err))
		return
	}
	var dir string
	var found bool
	for _, s := range ss {
		if s.ID == id {
			dir, found = s.Directory, true
			break
		}
	}
	if !found {
		writeErr(w, 404, "not_found", "no such session")
		return
	}
	ctx := r.Context()
	porcelain, err := git(ctx, dir, "status", "--porcelain")
	if err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			writeErr(w, 503, "git_unavailable", "git is not on PATH")
			return
		}
		// git refused the directory. Whether it is a plain folder or a tree we cannot read, the
		// answer the operator needs is the same: there is no work tree here to show. Matching on
		// git's stderr would buy nothing but a translation and a locale dependency.
		writeJSON(w, 200, gitStatusView{Files: []changedFile{}, NotGitRepo: true})
		return
	}
	base, err := diffBase(ctx, dir)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	stat, statErr := git(ctx, dir, "diff", "--stat", base)
	diff, diffErr := git(ctx, dir, "diff", base)
	if statErr != nil || diffErr != nil {
		h.fail(w, r, errors.Join(statErr, diffErr))
		return
	}
	capped, cut := capDiff(diff)
	writeJSON(w, 200, gitStatusView{porcelain, parsePorcelain(porcelain), stat, capped, cut, false})
}

// diffBase is what the work tree is compared with: HEAD, so staged edits show alongside unstaged
// ones. A branch with no commit yet has no HEAD, so it falls back to the empty tree, whose id
// `hash-object` computes without writing (it differs between SHA-1 and SHA-256 repositories).
func diffBase(ctx context.Context, dir string) (string, error) {
	if _, err := git(ctx, dir, "rev-parse", "--verify", "--quiet", "HEAD"); err == nil {
		return "HEAD", nil
	}
	out, err := gitCmd(ctx, dir, "hash-object", "-t", "tree", "--stdin").Output() // empty stdin: no entries
	return strings.TrimSpace(string(out)), err
}

// parsePorcelain reads `git status --porcelain`: two status characters, a space, then the path.
// A rename prints "old -> new" and the new path is the one that matters, so the arrow is dropped.
func parsePorcelain(out string) []changedFile {
	files := make([]changedFile, 0, 8)
	for line := range strings.Lines(out) {
		if len(line) < 4 {
			continue
		}
		path := strings.TrimSpace(line[3:])
		if _, moved, found := strings.Cut(path, " -> "); found {
			path = moved
		}
		if path != "" {
			// both characters verbatim: " M" (unstaged) and "M " (staged) are different states
			files = append(files, changedFile{path, line[:2]})
		}
	}
	return files
}

// capDiff cuts the diff at the earlier of maxDiffLines lines or maxDiffBytes bytes, always on a
// line boundary so the client never renders half a line. It reports whether anything was cut.
func capDiff(diff string) (string, bool) {
	out := diff
	if len(out) > maxDiffBytes {
		if i := strings.LastIndexByte(out[:maxDiffBytes], '\n'); i >= 0 {
			out = out[:i+1]
		} else { // not even one line fits
			out = ""
		}
	}
	if strings.Count(out, "\n") <= maxDiffLines {
		return out, out != diff
	}
	var b strings.Builder
	n := 0
	for line := range strings.Lines(out) {
		if n == maxDiffLines {
			break
		}
		b.WriteString(line)
		n++
	}
	return strings.TrimSuffix(b.String(), "\n"), true
}

const (
	defaultMessages = 50
	maxMessages     = 200
	maxLabel        = 256 // bytes of an id, tool name or tool status
)

// messages reads a session's newest transcript through the provider and serves it normalized, scrubbed
// and capped. It is read-through: nothing is appended to the log or kept. The statuses are 200, 400,
// 401/403 (the chain), 404 (ErrSessionNotFound) and 502 (any other provider error, wrapped in
// ErrProvider so the cause is logged and never echoed); the store is never touched, so there is no 500.
func (h *handlers) messages(w http.ResponseWriter, r *http.Request) {
	limit, err := intParam(r.URL.Query(), "limit", defaultMessages, 1)
	if err != nil {
		writeErr(w, 400, "bad_request", err.Error())
		return
	}
	n := int(min(limit, maxMessages))
	got, err := h.p.Messages(r.Context(), r.PathValue("session_id"), n+1) // one extra says whether more existed
	if errors.Is(err, provider.ErrSessionNotFound) {
		writeErr(w, 404, "not_found", "no such session")
		return
	}
	if err != nil {
		h.fail(w, r, fmt.Errorf("%w: %w", commands.ErrProvider, err))
		return
	}
	truncated := len(got) > n
	if truncated {
		got = got[len(got)-n:]
	}
	out := make([]provider.Message, len(got))
	for i, m := range got {
		out[i] = h.cleanMessage(m)
		for _, p := range out[i].Parts {
			truncated = truncated || p.Truncated
		}
	}
	writeJSON(w, 200, struct {
		Messages  []provider.Message `json:"messages"`
		Truncated bool               `json:"truncated"`
	}{out, truncated})
}

// sessionUsage is the usage response: supported false means the provider cannot report usage, and
// an absent usage on a supported provider means a known session with no data yet.
type sessionUsage struct {
	Supported bool            `json:"supported"`
	Usage     *provider.Usage `json:"usage,omitempty"`
}

// usage serves what the provider reports a session has consumed. Like messages it is read-through:
// nothing is appended to the log or kept. With the capability off the provider is not called and the
// session is not checked. The statuses are 200, 401/403 (the chain), 404 (ErrSessionNotFound) and 502
// (any other provider error); the store is never touched, so there is no 500. The 502 log record
// carries no error text, because a provider error may quote a response body.
func (h *handlers) usage(w http.ResponseWriter, r *http.Request) {
	if !h.p.Capabilities().Usage {
		writeJSON(w, 200, sessionUsage{})
		return
	}
	u, err := h.p.Usage(r.Context(), r.PathValue("session_id"))
	switch {
	case errors.Is(err, provider.ErrSessionNotFound):
		writeErr(w, 404, "not_found", "no such session")
	case errors.Is(err, errors.ErrUnsupported):
		writeJSON(w, 200, sessionUsage{})
	case err != nil:
		h.log.Error("usage failed", "method", r.Method, "path", r.URL.Path)
		writeErr(w, 502, "provider_error", "provider call failed")
	default:
		writeJSON(w, 200, sessionUsage{Supported: true, Usage: u})
	}
}

// cleanMessage forces the role and every part type into the known sets (anything else is "other" with
// no payload, whatever the provider) and scrubs and caps what is left.
func (h *handlers) cleanMessage(m provider.Message) provider.Message {
	role := m.Role
	if role != "user" && role != "assistant" && role != "system" {
		role = "other"
	}
	out := provider.Message{ID: h.label(m.ID), Role: role, Time: m.Time, Parts: make([]provider.Part, len(m.Parts))}
	for i, p := range m.Parts {
		out.Parts[i] = h.cleanPart(p)
	}
	return out
}

func (h *handlers) cleanPart(p provider.Part) provider.Part {
	out := provider.Part{Type: p.Type, Truncated: p.Truncated}
	switch {
	case p.Type == "text" || p.Type == "reasoning":
		var cut bool
		out.Text, cut = h.cleanText(p.Text, h.svc.ScrubText)
		out.Truncated = out.Truncated || cut
	case p.Type == "tool" && p.Tool != nil:
		t := &provider.ToolCall{Name: h.label(p.Tool.Name), Status: h.label(p.Tool.Status)}
		var c1, c2 bool
		t.Input, c1 = h.cleanText(p.Tool.Input, h.svc.ScrubToolInput)
		t.Output, c2 = h.cleanText(p.Tool.Output, h.svc.ScrubText)
		out.Tool, out.Truncated = t, out.Truncated || c1 || c2
	default:
		out = provider.Part{Type: "other"}
	}
	return out
}

// cleanText scrubs the WHOLE text first and caps after, so a cut can never split a secret into a
// fragment the patterns no longer match, nor leave a JSON key unseen. It reports any cut.
func (h *handlers) cleanText(s string, scrub func(string) (string, bool)) (string, bool) {
	out, cut := scrub(s)
	out, cut2 := capDiff(out)
	return out, cut || cut2
}

// label scrubs an identifier-like field and keeps at most maxLabel bytes, on a rune boundary.
func (h *handlers) label(s string) string {
	s, _ = h.svc.ScrubText(s)
	if len(s) <= maxLabel {
		return s
	}
	i := maxLabel
	for i > 0 && !utf8.RuneStart(s[i]) {
		i--
	}
	return s[:i]
}

// git runs one read-only git command in dir. The pager is off and the global and system config are
// blanked so a user's pager, editor or credential helper cannot reach this process's stdout or
// block it waiting on a terminal; GIT_TERMINAL_PROMPT keeps a private remote from hanging the
// request on a password prompt. Only git's exit status crosses back — its stderr is discarded, so
// a path or a URL in there can never reach a response.
func git(ctx context.Context, dir string, args ...string) (string, error) {
	out, err := gitCmd(ctx, dir, args...).Output()
	return string(out), err
}

func gitCmd(ctx context.Context, dir string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir, "--no-pager"}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=", "GIT_CONFIG_SYSTEM=", "GIT_TERMINAL_PROMPT=0")
	procattr.NoWindow(cmd)
	return cmd
}
