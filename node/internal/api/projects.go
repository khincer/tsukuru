package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"tsukuru/node/internal/commands"
	"tsukuru/node/internal/events"
	"tsukuru/node/internal/projects"
	"tsukuru/node/internal/provider"
)

// projectView is a registered project as the API serves it. The key is internal.
type projectView struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Path      string `json:"path"`
	CreatedAt string `json:"created_at"`
}

func viewOfProject(p events.Project) projectView {
	return projectView{p.ID, p.Name, p.Path, p.CreatedAt.UTC().Format(time.RFC3339)}
}

// projectSummary is one entry of GET /projects: the project plus what its member sessions are
// doing. Sessions counts members per provider (only providers with at least one).
type projectSummary struct {
	projectView
	Sessions map[string]int `json:"sessions"`
	Waiting  int            `json:"waiting"`
	Busy     int            `json:"busy"`
}

// rootsOf is the membership view of the registered projects.
func rootsOf(ps []events.Project) []projects.Root {
	out := make([]projects.Root, len(ps))
	for i, p := range ps {
		out[i] = projects.Root{ID: p.ID, Key: p.Key}
	}
	return out
}

// membership maps every session that belongs to a project to that project's id. It is
// computed on every read and never stored.
func membership(roots []projects.Root, ss []provider.Session) map[string]string {
	out := map[string]string{}
	for _, s := range ss {
		if id, ok := projects.Match(roots, s.Directory); ok {
			out[s.ID] = id
		}
	}
	return out
}

// listSessions is the provider listing every project route reads; a failure is a provider
// failure (502), as on GET /sessions.
func (h *handlers) listSessions(ctx context.Context) ([]provider.Session, error) {
	ss, err := h.p.Sessions(ctx)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", commands.ErrProvider, err)
	}
	return ss, nil
}

func (h *handlers) listProjects(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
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
	asOf, status, err := h.st.SessionStatus(ctx)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	asOf2, pending, err := h.st.Pending(ctx)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	of := membership(rootsOf(ps), ss)
	out := make([]projectSummary, len(ps))
	at := map[string]*projectSummary{}
	for i, p := range ps {
		out[i] = projectSummary{projectView: viewOfProject(p), Sessions: map[string]int{}}
		at[p.ID] = &out[i]
	}
	for _, s := range ss {
		if p := at[of[s.ID]]; p != nil {
			p.Sessions[s.Provider]++
			if status[s.ID] == "busy" {
				p.Busy++
			}
		}
	}
	for _, a := range pending {
		if p := at[of[a.SessionID]]; p != nil {
			p.Waiting++
		}
	}
	writeJSON(w, 200, struct {
		AsOf     int64            `json:"as_of_seq"`
		Projects []projectSummary `json:"projects"`
	}{min(asOf, asOf2), out})
}

// msgBadPath is the one answer for every refused path: it never says which test failed or
// echoes the path.
const msgBadPath = "path must be an existing folder"

func (h *handlers) createProject(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Path string  `json:"path"`
		Name *string `json:"name"`
	}
	if !readJSON(w, r, &b) {
		return
	}
	dir, err := projects.Clean(b.Path)
	if err == nil {
		var fi os.FileInfo
		if fi, err = os.Stat(dir); err == nil && !fi.IsDir() {
			err = errors.New("not a directory")
		}
	}
	if err != nil { // never logged: the error names the path
		writeErr(w, 400, "bad_request", msgBadPath)
		return
	}
	name := projects.DefaultName(dir)
	if b.Name != nil {
		var ok bool
		if name, ok = projects.ValidName(*b.Name); !ok {
			writeErr(w, 400, "bad_request", "name must be 1 to 80 characters")
			return
		}
	}
	p, err := h.st.CreateProject(r.Context(), dir, projects.Key(dir), name)
	if errors.Is(err, events.ErrProjectExists) {
		writeErr(w, 409, "project_exists", "project already added")
		return
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, 201, viewOfProject(p))
}

func (h *handlers) renameProject(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Name *string `json:"name"`
	}
	if !readJSON(w, r, &b) {
		return
	}
	var name string
	ok := b.Name != nil
	if ok {
		name, ok = projects.ValidName(*b.Name)
	}
	if !ok {
		writeErr(w, 400, "bad_request", "name must be 1 to 80 characters")
		return
	}
	p, found, err := h.st.RenameProject(r.Context(), r.PathValue("project_id"), name)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	if !found {
		writeErr(w, 404, "unknown_project", "no such project")
		return
	}
	writeJSON(w, 200, viewOfProject(p))
}

func (h *handlers) deleteProject(w http.ResponseWriter, r *http.Request) {
	found, err := h.st.DeleteProject(r.Context(), r.PathValue("project_id"))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	if !found {
		writeErr(w, 404, "unknown_project", "no such project")
		return
	}
	w.WriteHeader(204)
}

// projectOf is the project id of session sid, or nil when it belongs to no project.
func projectOf(of map[string]string, sid string) *string {
	if id, ok := of[sid]; ok {
		return &id
	}
	return nil
}

// sessionView is one session as GET /sessions and GET /projects/{id}/sessions serve it: the
// provider's session, its latest status from the log and the project it belongs to.
type sessionView struct {
	provider.Session
	Status  string  `json:"status"`
	Project *string `json:"project"`
}

// writeSessions serves the provider's sessions with status and project; a non-empty only keeps
// the members of that project.
func (h *handlers) writeSessions(w http.ResponseWriter, r *http.Request, only string) {
	ctx := r.Context()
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
	asOf, status, err := h.st.SessionStatus(ctx)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	of := membership(rootsOf(ps), ss)
	out := make([]sessionView, 0, len(ss))
	for _, s := range ss {
		if only != "" && of[s.ID] != only {
			continue
		}
		st := status[s.ID]
		if st != "busy" && st != "idle" { // retry and anything new read as unknown
			st = "unknown"
		}
		out = append(out, sessionView{s, st, projectOf(of, s.ID)})
	}
	writeJSON(w, 200, struct {
		AsOf     int64         `json:"as_of_seq"`
		Sessions []sessionView `json:"sessions"`
	}{asOf, out})
}

// createSession starts a session on the named provider in the project's folder. The folder is
// never taken from the request: it is the registered project's path, so a paired device can
// start agents only where the user added a project. Neither the prompt nor the folder appears
// in an answer or a log line.
func (h *handlers) createSession(w http.ResponseWriter, r *http.Request) {
	key, ok := idemKey(w, r)
	if !ok {
		return
	}
	var b struct {
		Provider string `json:"provider"`
		Prompt   string `json:"prompt"`
	}
	if !readJSON(w, r, &b) {
		return
	}
	if b.Provider == "" {
		writeErr(w, 400, "bad_request", "provider must be named")
		return
	}
	if strings.TrimSpace(b.Prompt) == "" {
		writeErr(w, 400, "bad_request", "prompt must not be empty")
		return
	}
	p, found, err := h.st.Project(r.Context(), r.PathValue("project_id"))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	if !found {
		writeErr(w, 404, "unknown_project", "no such project")
		return
	}
	id, again, err := h.svc.CreateSessionKeyed(detached(r), key, b.Provider, p.ID, p.Path, b.Prompt)
	markReplayed(w, again)
	if errors.Is(err, commands.ErrNoProvider) {
		writeErr(w, 409, "provider_unavailable", "provider cannot start a session now")
		return
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, 202, map[string]string{"session_id": id})
}

func (h *handlers) projectSessions(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("project_id")
	_, found, err := h.st.Project(r.Context(), id)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	if !found {
		writeErr(w, 404, "unknown_project", "no such project")
		return
	}
	h.writeSessions(w, r, id)
}
