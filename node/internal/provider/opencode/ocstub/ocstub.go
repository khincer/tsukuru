// Package ocstub is an in-process stand-in for the OpenCode 1.18.33 HTTP/SSE
// server. It implements the endpoints the adapter uses, with first-writer-wins
// permission replies, so contract tests need no real OpenCode. Test support only.
package ocstub

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
)

type Stub struct {
	srv  *httptest.Server
	pw   string
	done chan struct{}
	once sync.Once

	mu         sync.Mutex // guards everything below
	version    string
	healthy    bool
	failStatus int               // 0 = replies work
	replies    int               // replies that found the permission pending
	seq        int               // event and session counter
	pending    map[string]string // permission id -> session id
	busy       map[string]bool
	subs       map[chan string]bool
	subCount   int               // /event subscriptions accepted so far
	dropping   bool              // /event answers 503 while DropStream's callback runs
	drop       chan struct{}     // closed (and replaced) by DropStream to end every open stream
	sessions   []string          // raw POST /session bodies
	ids        []string          // session ids GET /session lists, in first-seen order
	prompts    int               // prompt_async calls
	projects   map[string]string // session id -> project (default prj_stub)
	listings   int               // GET /session calls
	failList   int               // 0 = GET /session works
	errs       map[string]any    // session id -> error on its newest assistant message
	failMsgs   int               // 0 = GET /session/{id}/message works
	dirs       map[string]string // session id -> directory query of its POST /session (default /stub)
	createdIn  []string          // directory query of every POST /session that had one
	failNew    int               // 0 = POST /session works
}

// New starts a stub. An empty password disables auth.
func New(password string) *Stub {
	s := &Stub{pw: password, done: make(chan struct{}), version: "1.18.33", healthy: true,
		pending: map[string]string{}, busy: map[string]bool{}, projects: map[string]string{}, dirs: map[string]string{}, errs: map[string]any{}, subs: map[chan string]bool{}, drop: make(chan struct{})}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /global/health", s.health)
	mux.HandleFunc("GET /event", s.event)
	mux.HandleFunc("GET /session", s.listSessions)
	mux.HandleFunc("POST /session", s.createSession)
	mux.HandleFunc("POST /session/{id}/prompt_async", s.prompt)
	mux.HandleFunc("POST /session/{id}/abort", s.abort)
	mux.HandleFunc("POST /permission/{id}/reply", s.reply)
	mux.HandleFunc("GET /permission", s.listPermissions)
	mux.HandleFunc("GET /session/status", s.sessionStatus)
	mux.HandleFunc("GET /session/{id}/message", s.messages)
	s.srv = httptest.NewServer(s.authed(mux))
	return s
}

func (s *Stub) URL() string { return s.srv.URL }

// Close stops every stream handler, then the server.
func (s *Stub) Close() {
	s.once.Do(func() { close(s.done) })
	s.srv.Close()
}

// Replies counts replies that found their permission pending.
func (s *Stub) Replies() int { s.mu.Lock(); defer s.mu.Unlock(); return s.replies }

// Pending lists the unresolved permission ids, sorted.
func (s *Stub) Pending() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pendingIDs("")
}

// Sessions returns the raw body of every POST /session.
func (s *Stub) Sessions() []string { s.mu.Lock(); defer s.mu.Unlock(); return slices.Clone(s.sessions) }

// Prompts counts the prompt_async calls so far.
func (s *Stub) Prompts() int { s.mu.Lock(); defer s.mu.Unlock(); return s.prompts }

// AddSession seeds a session that GET /session lists. Sessions first seen through
// Ask or POST /session are listed too; each id once.
func (s *Stub) AddSession(sid string) { s.mu.Lock(); defer s.mu.Unlock(); s.know(sid) }

// AddSessionIn seeds a session in the given project.
func (s *Stub) AddSessionIn(sid, project string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.know(sid)
	s.projects[sid] = project
}

// FailSessions makes GET /session answer status (still counted by Listings); 0 restores it.
func (s *Stub) FailSessions(status int) { s.mu.Lock(); s.failList = status; s.mu.Unlock() }

// FailMessages makes GET /session/{id}/message answer status; 0 restores it.
func (s *Stub) FailMessages(status int) { s.mu.Lock(); s.failMsgs = status; s.mu.Unlock() }

// Fail simulates the run failing: session.error (MessageAbortedError), then idle, and
// the session's newest assistant message carries the error until the next busy.
func (s *Stub) Fail(sid string) { s.mu.Lock(); defer s.mu.Unlock(); s.fail(sid) }

// Listings counts the GET /session calls so far.
func (s *Stub) Listings() int { s.mu.Lock(); defer s.mu.Unlock(); return s.listings }

// know lists sid unless it already is (mu held).
func (s *Stub) know(sid string) {
	if !slices.Contains(s.ids, sid) {
		s.ids = append(s.ids, sid)
	}
}

// Subscriptions counts the /event subscriptions accepted so far, dropped ones included.
func (s *Stub) Subscriptions() int { s.mu.Lock(); defer s.mu.Unlock(); return s.subCount }

// DropStream ends every open /event stream and answers 503 on /event while during
// runs; state changes made by during are never streamed, only visible to REST and
// to later subscribers. Afterwards /event accepts subscriptions again.
func (s *Stub) DropStream(during func()) {
	s.mu.Lock()
	close(s.drop)
	s.drop = make(chan struct{})
	clear(s.subs) // dropped streams must not see emits made from now on
	s.dropping = true
	s.mu.Unlock()
	defer func() { s.mu.Lock(); s.dropping = false; s.mu.Unlock() }()
	if during != nil {
		during()
	}
}

// FailReplies makes every later reply return status with body {"_tag":"StubFailure"}; 0 restores it.
func (s *Stub) FailReplies(status int) { s.mu.Lock(); s.failStatus = status; s.mu.Unlock() }
func (s *Stub) SetVersion(v string)    { s.mu.Lock(); s.version = v; s.mu.Unlock() }
func (s *Stub) SetHealthy(b bool)      { s.mu.Lock(); s.healthy = b; s.mu.Unlock() }

// Ask simulates the agent asking: session busy, then permission.asked.
func (s *Stub) Ask(sid, pid string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.know(sid)
	s.setBusy(sid)
	s.pending[pid] = sid
	s.emit("permission.asked", map[string]any{"id": pid, "sessionID": sid, "permission": "bash", "patterns": []string{"echo hi"}})
}

// ResolveExternally simulates the TUI answering pid: permission.replied only.
func (s *Stub) ResolveExternally(pid string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.resolve(pid, "once")
}

// Idle simulates the run ending: session.status idle, then session.idle.
func (s *Stub) Idle(sid string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.setIdle(sid)
}

// authed enforces basic auth (user opencode) on every route, health included.
func (s *Stub) authed(next http.Handler) http.Handler { return basicAuth(s.pw, next) }

// emit broadcasts one frame to every subscriber (mu held). ponytail: a full
// subscriber buffer drops the frame; tests never queue 256 events.
func (s *Stub) emit(typ string, props any) {
	s.seq++
	b, _ := json.Marshal(map[string]any{"id": fmt.Sprintf("evt_%d", s.seq), "type": typ, "properties": props})
	for ch := range s.subs {
		select {
		case ch <- string(b):
		default:
		}
	}
}

func statusProps(sid, typ string) map[string]any {
	return map[string]any{"sessionID": sid, "status": map[string]string{"type": typ}}
}

func (s *Stub) setBusy(sid string) {
	s.busy[sid] = true
	delete(s.errs, sid)
	s.emit("session.status", statusProps(sid, "busy"))
}

func (s *Stub) setIdle(sid string) {
	delete(s.busy, sid)
	s.emit("session.status", statusProps(sid, "idle"))
	s.emit("session.idle", map[string]string{"sessionID": sid})
}

// resolve removes pid from pending and emits replied (mu held).
func (s *Stub) resolve(pid, reply string) {
	s.emit("permission.replied", map[string]string{"sessionID": s.pending[pid], "requestID": pid, "reply": reply})
	delete(s.pending, pid)
}

// pendingIDs lists pending ids of sid (all when empty), sorted (mu held).
func (s *Stub) pendingIDs(sid string) []string {
	ids := []string{}
	for pid, owner := range s.pending {
		if sid == "" || owner == sid {
			ids = append(ids, pid)
		}
	}
	slices.Sort(ids)
	return ids
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func (s *Stub) health(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	h := map[string]any{"healthy": s.healthy, "version": s.version}
	s.mu.Unlock()
	writeJSON(w, 200, h)
}

func (s *Stub) event(w http.ResponseWriter, r *http.Request) {
	fl, ok := w.(http.Flusher)
	if !ok {
		w.WriteHeader(500)
		return
	}
	ch := make(chan string, 256)
	s.mu.Lock()
	if s.dropping {
		s.mu.Unlock()
		w.WriteHeader(503)
		return
	}
	s.subs[ch] = true // registered before server.connected, so nothing after it is missed
	s.subCount++
	drop := s.drop
	s.mu.Unlock()
	defer func() { s.mu.Lock(); delete(s.subs, ch); s.mu.Unlock() }()

	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(200)
	fmt.Fprint(w, "data: {\"type\":\"server.connected\",\"properties\":{}}\n\n")
	fl.Flush()
	for {
		select {
		case f := <-ch:
			fmt.Fprintf(w, "data: %s\n\n", f)
			fl.Flush()
		case <-r.Context().Done():
			return
		case <-drop:
			return
		case <-s.done:
			return
		}
	}
}

// createSession records the body and, when given, the directory query (the 1.x scoping, an
// assumption not checked against a live 1.x server), which the listing then serves.
func (s *Stub) createSession(w http.ResponseWriter, r *http.Request) {
	var body json.RawMessage
	json.NewDecoder(r.Body).Decode(&body)
	s.mu.Lock()
	if s.failNew != 0 {
		code := s.failNew
		s.mu.Unlock()
		writeJSON(w, code, map[string]string{"_tag": "StubFailure"})
		return
	}
	s.seq++
	s.sessions = append(s.sessions, string(body))
	id := fmt.Sprintf("ses_%d", s.seq)
	s.know(id)
	if d := r.URL.Query().Get("directory"); d != "" {
		s.dirs[id] = d
		s.createdIn = append(s.createdIn, d)
	}
	s.mu.Unlock()
	writeJSON(w, 200, map[string]string{"id": id})
}

// CreatedIn lists the directory query of every POST /session that carried one, in order.
func (s *Stub) CreatedIn() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.createdIn)
}

// FailCreate makes POST /session answer status; 0 restores it.
func (s *Stub) FailCreate(status int) { s.mu.Lock(); s.failNew = status; s.mu.Unlock() }

// listSessions answers a bare Session[] carrying every field OpenCode 1.18.33 requires.
func (s *Stub) listSessions(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.listings++
	if s.failList != 0 {
		status := s.failList
		s.mu.Unlock()
		writeJSON(w, status, map[string]string{"_tag": "StubFailure"})
		return
	}
	out := []map[string]any{}
	for _, id := range s.ids {
		out = append(out, map[string]any{"id": id, "slug": id, "projectID": cmp.Or(s.projects[id], "prj_stub"), "directory": cmp.Or(s.dirs[id], "/stub"),
			"title": "Session " + id, "version": s.version, "time": map[string]int{"created": 1, "updated": 2}})
	}
	s.mu.Unlock()
	writeJSON(w, 200, out)
}

func (s *Stub) prompt(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.prompts++
	s.mu.Unlock()
	w.WriteHeader(204)
}

// fail records and emits the abort error, then idle (mu held).
func (s *Stub) fail(sid string) {
	e := map[string]any{"name": "MessageAbortedError", "data": map[string]string{"message": "Aborted"}}
	s.errs[sid] = e
	s.emit("session.error", map[string]any{"sessionID": sid, "error": e})
	s.setIdle(sid)
}

// abort ends the run: session.error (MessageAbortedError), then idle.
func (s *Stub) abort(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.fail(r.PathValue("id"))
	s.mu.Unlock()
	writeJSON(w, 200, true)
}

// messages answers oldest-first [user, assistant]; the assistant carries info.error
// after a failure. Unknown sessions are 404.
func (s *Stub) messages(w http.ResponseWriter, r *http.Request) {
	sid := r.PathValue("id")
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failMsgs != 0 {
		writeJSON(w, s.failMsgs, map[string]string{"_tag": "StubFailure"})
		return
	}
	if !slices.Contains(s.ids, sid) {
		writeJSON(w, 404, map[string]string{"_tag": "NotFoundError"})
		return
	}
	asst := map[string]any{"role": "assistant"}
	if e, ok := s.errs[sid]; ok {
		asst["error"] = e
	}
	writeJSON(w, 200, []any{map[string]any{"info": map[string]any{"role": "user"}}, map[string]any{"info": asst}})
}

// reply is first-writer-wins: the first valid reply emits replied and idle, later
// ones get 404 PermissionNotFoundError.
func (s *Stub) reply(w http.ResponseWriter, r *http.Request) {
	pid := r.PathValue("id")
	var body struct{ Reply string }
	json.NewDecoder(r.Body).Decode(&body)
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.failStatus != 0:
		writeJSON(w, s.failStatus, map[string]string{"_tag": "StubFailure"})
	case !slices.Contains([]string{"once", "always", "reject"}, body.Reply):
		writeJSON(w, 400, map[string]any{"name": "BadRequest", "data": map[string]string{"kind": "Payload"}})
	case s.pending[pid] == "":
		writeJSON(w, 404, map[string]string{"_tag": "PermissionNotFoundError", "requestID": pid})
	default:
		sid := s.pending[pid]
		s.replies++
		s.resolve(pid, body.Reply)
		s.setIdle(sid)
		writeJSON(w, 200, true)
	}
}

func (s *Stub) listPermissions(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	out := []map[string]any{}
	for _, pid := range s.pendingIDs("") {
		out = append(out, map[string]any{"id": pid, "sessionID": s.pending[pid], "permission": "bash", "patterns": []string{"echo hi"}})
	}
	s.mu.Unlock()
	writeJSON(w, 200, out)
}

func (s *Stub) sessionStatus(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	out := map[string]map[string]string{}
	for sid := range s.busy {
		out[sid] = map[string]string{"type": "busy"}
	}
	s.mu.Unlock()
	writeJSON(w, 200, out)
}
