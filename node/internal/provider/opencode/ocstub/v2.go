package ocstub

import (
	"bytes"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// V2 is an in-process stand-in for the OpenCode 2.0.29 HTTP/SSE server. Unlike the v1 stub
// its health endpoint is public text/html and only /api/* requires the Basic credential.
// Every body it serves validates against testdata/opencode-2.0.29-subset.json. Test support only.
type V2 struct {
	srv  *httptest.Server
	done chan struct{}
	once sync.Once

	mu      sync.Mutex // guards everything below
	seq     int
	ids     []string               // session ids GET /api/session lists, in first-seen order
	pending map[string]string      // permission id -> session id
	active  map[string]bool        // sessions GET /api/session/active lists
	failAct int                    // status GET /api/session/active answers with, 0 = none
	reqs    []string               // "METHOD path" of every request, in arrival order
	bodies  []string               // "POST path?query body" of every POST, in arrival order
	clash   map[string]bool        // sessions whose prompt answers 409 ConflictError
	history map[string]int         // seeded message count per session; absent = the two-message default
	outcome map[string]string      // outcome of the default history's idle message; absent = succeeded
	usage   map[string]seededUsage // cost and tokens per session; absent = zeros
	errs    map[string]string      // error of that idle message, "" = none
	runs    map[string]int         // runs Finish ended per session; the n-th makes a new idle message id
	dirs    map[string]string      // location.directory a session was created in; absent = /stub
	failNew int                    // status POST /api/session answers with, 0 = none
	subs    map[chan string]struct{}
}

// NewV2 starts a v2 stub. An empty password disables auth.
func NewV2(password string) *V2 {
	s := &V2{done: make(chan struct{}), pending: map[string]string{}, history: map[string]int{}, outcome: map[string]string{}, usage: map[string]seededUsage{}, errs: map[string]string{}, runs: map[string]int{}, dirs: map[string]string{}, clash: map[string]bool{}, active: map[string]bool{}, subs: map[chan string]struct{}{}}
	api := http.NewServeMux()
	api.HandleFunc("GET /api/info", s.info)
	api.HandleFunc("GET /api/session", s.listSessions)
	api.HandleFunc("POST /api/session", s.createSession)
	api.HandleFunc("GET /api/session/active", s.listActive)
	api.HandleFunc("GET /api/session/{id}", s.getSession)
	api.HandleFunc("GET /api/permission/request", s.listPermissions)
	api.HandleFunc("GET /api/session/{id}/permission", s.sessionPermissions)
	api.HandleFunc("GET /api/session/{id}/message", s.messages)
	api.HandleFunc("POST /api/session/{id}/permission/{pid}/reply", s.reply)
	api.HandleFunc("POST /api/session/{id}/prompt", s.prompt)
	api.HandleFunc("POST /api/session/{id}/interrupt", s.interrupt)
	api.HandleFunc("GET /api/event", s.event)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /global/health", s.health)
	mux.Handle("/api/", basicAuth(password, api))
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body []byte
		if r.Method == "POST" {
			body, _ = io.ReadAll(r.Body)
			r.Body = io.NopCloser(bytes.NewReader(body))
		}
		s.mu.Lock()
		s.reqs = append(s.reqs, r.Method+" "+r.URL.Path)
		if r.Method == "POST" {
			s.bodies = append(s.bodies, "POST "+r.URL.RequestURI()+" "+string(body))
		}
		s.mu.Unlock()
		mux.ServeHTTP(w, r)
	}))
	return s
}

func (s *V2) URL() string { return s.srv.URL }

// Close stops every stream handler, then the server.
func (s *V2) Close() {
	s.once.Do(func() { close(s.done) })
	s.srv.Close()
}

// AddSession seeds a session that GET /api/session lists; each id once.
func (s *V2) AddSession(sid string) { s.mu.Lock(); defer s.mu.Unlock(); s.know(sid) }

// Ask simulates the agent asking: the session is active and pid is pending.
func (s *V2) Ask(sid, pid string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.know(sid)
	s.active[sid] = true
	s.pending[pid] = sid
}

// know lists sid unless it already is (mu held).
func (s *V2) know(sid string) {
	if !slices.Contains(s.ids, sid) {
		s.ids = append(s.ids, sid)
	}
}

// basicAuth enforces Basic auth (user opencode) with a constant-time compare; an empty
// password disables it.
func basicAuth(pw string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if pw != "" {
			u, p, ok := r.BasicAuth()
			if !ok || subtle.ConstantTimeCompare([]byte(u), []byte("opencode"))&subtle.ConstantTimeCompare([]byte(p), []byte(pw)) != 1 {
				w.Header().Set("WWW-Authenticate", `Basic realm="Secure Area"`)
				w.WriteHeader(401)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (s *V2) health(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprint(w, "<!doctype html><html><body>OpenCode</body></html>")
}

func (s *V2) info(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]any{"version": "2.0.29", "pid": 1, "urls": []string{s.srv.URL}, "paths": map[string]string{"tmp": "/tmp"}})
}

// SeedUsage sets the cost and tokens the session reports (Session.Info.cost and .tokens);
// without it they are all zero.
func (s *V2) SeedUsage(sid string, cost float64, input, output, reasoning, cacheRead, cacheWrite int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.know(sid)
	s.usage[sid] = seededUsage{cost, input, output, reasoning, cacheRead, cacheWrite}
}

// seededUsage is the cost and token totals SeedUsage records.
type seededUsage struct {
	cost                                            float64
	input, output, reasoning, cacheRead, cacheWrite int
}

// session is the Session.Info the stub serves for id (mu held).
func (s *V2) session(id string) map[string]any {
	u := s.usage[id]
	dir := s.dirs[id]
	if dir == "" {
		dir = "/stub"
	}
	return map[string]any{"id": id, "projectID": "prj_stub", "title": "Session " + id, "cost": u.cost,
		"tokens":   map[string]any{"input": u.input, "output": u.output, "reasoning": u.reasoning, "cache": map[string]int{"read": u.cacheRead, "write": u.cacheWrite}},
		"time":     map[string]int{"created": 1, "updated": 2},
		"location": map[string]string{"directory": dir}}
}

func (s *V2) listSessions(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	out := []map[string]any{}
	for _, id := range s.ids {
		out = append(out, s.session(id))
	}
	s.mu.Unlock()
	writeJSON(w, 200, map[string]any{"data": out, "cursor": map[string]any{}})
}

// getSession answers GET /api/session/{id} (session.get): the Session.Info of a listed session,
// 404 SessionNotFoundError otherwise.
func (s *V2) getSession(w http.ResponseWriter, r *http.Request) {
	sid := r.PathValue("id")
	s.mu.Lock()
	known := slices.Contains(s.ids, sid)
	info := s.session(sid)
	s.mu.Unlock()
	if !known {
		sessionNotFound(w, sid)
		return
	}
	writeJSON(w, 200, map[string]any{"data": info})
}

// createSession answers session.create: a new listed session, in body.location.directory when
// one is given (served back as its location), else in /stub.
func (s *V2) createSession(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Location *struct {
			Directory string `json:"directory"`
		} `json:"location"`
	}
	json.NewDecoder(r.Body).Decode(&body)
	s.mu.Lock()
	if s.failNew != 0 {
		code := s.failNew
		s.mu.Unlock()
		writeJSON(w, code, map[string]string{"_tag": "StubFailure"})
		return
	}
	s.seq++
	id := "ses_" + strconv.Itoa(s.seq)
	s.know(id)
	if body.Location != nil && body.Location.Directory != "" {
		s.dirs[id] = body.Location.Directory
	}
	info := s.session(id)
	s.mu.Unlock()
	writeJSON(w, 200, map[string]any{"data": info})
}

// FailCreate makes POST /api/session answer status; 0 restores it.
func (s *V2) FailCreate(status int) { s.mu.Lock(); s.failNew = status; s.mu.Unlock() }

func (s *V2) listActive(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	if s.failAct != 0 {
		code := s.failAct
		s.mu.Unlock()
		w.WriteHeader(code)
		return
	}
	out := map[string]map[string]string{}
	for sid := range s.active {
		out[sid] = map[string]string{"type": "running"}
	}
	s.mu.Unlock()
	writeJSON(w, 200, map[string]any{"data": out})
}

func (s *V2) listPermissions(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	out := []map[string]any{}
	for _, pid := range slices.Sorted(maps.Keys(s.pending)) {
		out = append(out, map[string]any{"id": pid, "sessionID": s.pending[pid], "action": "bash", "resources": []string{"echo hi"}})
	}
	s.mu.Unlock()
	writeJSON(w, 200, map[string]any{"location": map[string]string{"directory": "/stub"}, "data": out})
}

// sessionPermissions lists the permissions the session owns (Permission.Request), oldest id
// first; an unknown session is 404 SessionNotFoundError.
func (s *V2) sessionPermissions(w http.ResponseWriter, r *http.Request) {
	sid := r.PathValue("id")
	s.mu.Lock()
	known := slices.Contains(s.ids, sid)
	out := []map[string]any{}
	for _, pid := range slices.Sorted(maps.Keys(s.pending)) {
		if s.pending[pid] == sid {
			out = append(out, map[string]any{"id": pid, "sessionID": sid, "action": "bash", "resources": []string{"echo hi"}})
		}
	}
	s.mu.Unlock()
	if !known {
		writeJSON(w, 404, map[string]string{"_tag": "SessionNotFoundError", "sessionID": sid, "message": "session not found"})
		return
	}
	writeJSON(w, 200, map[string]any{"data": out})
}

// Interrupt models an interrupt of a running session as the live server does it: its pending
// permissions are removed without a permission.replied, it stops being active, its newest
// message becomes an interrupted idle message, and session.execution.interrupted is emitted.
func (s *V2) Interrupt(sid string) {
	s.mu.Lock()
	for pid, owner := range s.pending {
		if owner == sid {
			delete(s.pending, pid)
		}
	}
	delete(s.active, sid)
	s.outcome[sid] = "interrupted"
	s.mu.Unlock()
	s.Emit(Frame("session.execution.interrupted", map[string]string{"reason": "user", "sessionID": sid}))
}

// Finish ends sid's run as the live server does: it stops being active and its newest message is a
// new idle message (a new id per call) with the outcome and, when errMsg is set, a ProviderError.
// It emits no frame; the test decides which ones the adapter sees.
func (s *V2) Finish(sid, outcome, errMsg string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.know(sid)
	delete(s.active, sid)
	s.outcome[sid], s.errs[sid] = outcome, errMsg
	s.runs[sid]++
}

// Forget removes the session: no record, no pending permission, no longer active.
func (s *V2) Forget(sid string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ids = slices.DeleteFunc(s.ids, func(id string) bool { return id == sid })
	delete(s.active, sid)
	for pid, owner := range s.pending {
		if owner == sid {
			delete(s.pending, pid)
		}
	}
}

// Activate lists sid as active without a session record, the state a per-session read of it
// answers 404 SessionNotFoundError to while GET /api/session/active still names it.
func (s *V2) Activate(sid string) { s.mu.Lock(); defer s.mu.Unlock(); s.active[sid] = true }

// SeedMessages gives the session n user messages, msg_1 (oldest) to msg_n (newest).
func (s *V2) SeedMessages(sid string, n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.know(sid)
	s.history[sid] = n
}

// Message paging as the live server does it: at most maxPage per request, defaultPage when
// no limit is given, and a cursor (cursor.next) that continues toward older messages.
const (
	maxPage     = 200
	defaultPage = 50
)

func invalid(w http.ResponseWriter, kind, msg string) {
	writeJSON(w, 400, map[string]string{"_tag": "InvalidRequestError", "kind": kind, "message": msg})
}

// badCursor is the live server's answer to an unusable cursor or a cursor combined with order.
func badCursor(w http.ResponseWriter, msg string) {
	writeJSON(w, 400, map[string]string{"_tag": "InvalidCursorError", "message": msg})
}

// messages answers the session's history, a user message then a succeeded idle message
// unless SeedMessages set one. A first page needs order=desc to list newest first; a cursor
// page continues that order and must not be combined with order. Unknown sessions are 404.
func (s *V2) messages(w http.ResponseWriter, r *http.Request) {
	sid := r.PathValue("id")
	s.mu.Lock()
	known := slices.Contains(s.ids, sid)
	seeded, hasSeed := s.history[sid]
	outcome := "succeeded"
	if o := s.outcome[sid]; o != "" {
		outcome = o
	}
	errMsg, runs := s.errs[sid], s.runs[sid]
	s.mu.Unlock()
	if !known {
		writeJSON(w, 404, map[string]string{"_tag": "SessionNotFoundError", "sessionID": sid, "message": "session not found"})
		return
	}
	var msgs []map[string]any // oldest first
	if hasSeed {
		for i := 1; i <= seeded; i++ {
			msgs = append(msgs, map[string]any{"id": "msg_" + strconv.Itoa(i), "type": "user", "text": "t", "time": map[string]int{"created": i}})
		}
	} else {
		idle := map[string]any{"id": "msg_2", "type": "idle", "outcome": outcome, "time": map[string]int{"created": 2}}
		if runs > 0 {
			idle["id"] = "msg_idle_" + strconv.Itoa(runs)
		}
		if errMsg != "" {
			idle["error"] = map[string]string{"type": "ProviderError", "message": errMsg}
		}
		msgs = []map[string]any{
			{"id": "msg_1", "type": "user", "text": "hi", "time": map[string]int{"created": 1}},
			idle,
		}
	}
	q := r.URL.Query()
	limit := defaultPage
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > maxPage {
			invalid(w, "limit", "limit must be between 1 and "+strconv.Itoa(maxPage))
			return
		}
		limit = n
	}
	cursor, desc := q.Get("cursor"), q.Get("order") == "desc"
	offset := 0 // messages already served in newest-first order
	if cursor != "" {
		if q.Get("order") != "" {
			badCursor(w, "cursor cannot be combined with order")
			return
		}
		n, err := strconv.Atoi(strings.TrimPrefix(cursor, "cur_"))
		if err != nil || !strings.HasPrefix(cursor, "cur_") || n < 0 {
			badCursor(w, "invalid cursor")
			return
		}
		offset, desc = n, true
	}
	if desc {
		slices.Reverse(msgs)
	}
	if offset > len(msgs) {
		offset = len(msgs)
	}
	end := min(offset+limit, len(msgs))
	cur := map[string]any{}
	if desc && end < len(msgs) {
		cur["next"] = "cur_" + strconv.Itoa(end)
	}
	writeJSON(w, 200, map[string]any{"data": msgs[offset:end], "cursor": cur})
}

// reply resolves a pending permission of the session in the path (204); one the session does not
// own, or an unknown one, is 404 PermissionNotFoundError.
func (s *V2) reply(w http.ResponseWriter, r *http.Request) {
	pid := r.PathValue("pid")
	s.mu.Lock()
	owner, ok := s.pending[pid]
	ok = ok && owner == r.PathValue("id")
	if ok {
		delete(s.pending, pid)
	}
	s.mu.Unlock()
	if !ok {
		writeJSON(w, 404, map[string]string{"_tag": "PermissionNotFoundError", "requestID": pid, "message": "permission request not found"})
		return
	}
	w.WriteHeader(204)
}

// has reports whether the server knows sid: listed, or active (mu held).
func (s *V2) has(sid string) bool { return slices.Contains(s.ids, sid) || s.active[sid] }

func sessionNotFound(w http.ResponseWriter, sid string) {
	writeJSON(w, 404, map[string]string{"_tag": "SessionNotFoundError", "sessionID": sid, "message": "session not found"})
}

// Conflict makes a prompt to sid answer 409 ConflictError.
func (s *V2) Conflict(sid string) { s.mu.Lock(); s.clash[sid] = true; s.mu.Unlock() }

// prompt admits one input: an inbox item for a known session, 404 for an unknown one.
func (s *V2) prompt(w http.ResponseWriter, r *http.Request) {
	sid := r.PathValue("id")
	var body struct{ Text, Delivery string }
	json.NewDecoder(r.Body).Decode(&body)
	s.mu.Lock()
	known, clash := s.has(sid), s.clash[sid]
	s.mu.Unlock()
	switch {
	case !known:
		sessionNotFound(w, sid)
	case clash:
		writeJSON(w, 409, map[string]string{"_tag": "ConflictError", "message": "conflict"})
	default:
		writeJSON(w, 200, map[string]any{"data": map[string]any{"id": "msg_p", "sessionID": sid, "time": map[string]int{"created": 3},
			"type": "user", "payload": map[string]string{"text": body.Text}, "delivery": body.Delivery}})
	}
}

// interrupt stops a running session (Interrupt) and says so; an idle one is a no-op, an unknown
// one 404 SessionNotFoundError.
func (s *V2) interrupt(w http.ResponseWriter, r *http.Request) {
	sid := r.PathValue("id")
	s.mu.Lock()
	known, running := s.has(sid), s.active[sid]
	s.mu.Unlock()
	if !known {
		sessionNotFound(w, sid)
		return
	}
	if running {
		s.Interrupt(sid)
	}
	writeJSON(w, 200, map[string]bool{"interrupted": running})
}

// Bodies lists "POST path?query body" of every POST so far, in arrival order.
func (s *V2) Bodies() []string { s.mu.Lock(); defer s.mu.Unlock(); return slices.Clone(s.bodies) }

// FailActive makes GET /api/session/active answer with status (empty body); 0 restores it.
func (s *V2) FailActive(status int) { s.mu.Lock(); s.failAct = status; s.mu.Unlock() }

// Requests lists "METHOD path" of every request so far, in arrival order.
func (s *V2) Requests() []string { s.mu.Lock(); defer s.mu.Unlock(); return slices.Clone(s.reqs) }

// Frame renders one SSE data frame carrying the live event envelope.
func Frame(typ string, data any) string {
	b, _ := json.Marshal(map[string]any{"id": "evt_" + typ, "created": 0, "type": typ, "data": data})
	return "data: " + string(b) + "\n\n"
}

// Emit writes chunk verbatim, in one write, to every open event stream.
func (s *V2) Emit(chunk string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for ch := range s.subs {
		select {
		case ch <- chunk:
		default: // a stream that stopped reading is not waited for
		}
	}
}

// Comment writes the SSE heartbeat comment to every open event stream.
func (s *V2) Comment() { s.Emit(":\n\n") }

// event serves one SSE stream: server.connected, then whatever Emit and Comment write.
func (s *V2) event(w http.ResponseWriter, r *http.Request) {
	fl, ok := w.(http.Flusher)
	if !ok {
		w.WriteHeader(500)
		return
	}
	ch := make(chan string, 64)
	s.mu.Lock()
	s.subs[ch] = struct{}{}
	s.mu.Unlock()
	defer func() { s.mu.Lock(); delete(s.subs, ch); s.mu.Unlock() }()
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(200)
	fmt.Fprint(w, "data: {\"id\":\"evt_0\",\"created\":0,\"type\":\"server.connected\",\"data\":{}}\n\n")
	fl.Flush()
	for {
		select {
		case c := <-ch:
			fmt.Fprint(w, c)
			fl.Flush()
		case <-r.Context().Done():
			return
		case <-s.done:
			return
		}
	}
}
