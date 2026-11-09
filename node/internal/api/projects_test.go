package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"tsukuru/node/internal/commands"
	"tsukuru/node/internal/events"
	"tsukuru/node/internal/provider"
	"tsukuru/node/internal/provider/fake"
)

type projectBody struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Path      string `json:"path"`
	CreatedAt string `json:"created_at"`
}

type projectSummaryBody struct {
	projectBody
	Sessions map[string]int `json:"sessions"`
	Waiting  int            `json:"waiting"`
	Busy     int            `json:"busy"`
}

var prjID = regexp.MustCompile(`^prj-[0-9a-f]{16}$`)

// jsonStr renders s as a JSON string literal (a Windows path needs its backslashes escaped).
func jsonStr(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// addProject registers dir through the API and returns the created project.
func (g *rig) addProject(dir string, name ...string) projectBody {
	g.t.Helper()
	body := `{"path":` + jsonStr(dir)
	if len(name) > 0 {
		body += `,"name":` + jsonStr(name[0])
	}
	rec := g.call("POST", "/projects", body+`}`)
	g.want(rec, 201, "Project")
	var p projectBody
	decode(g.t, rec, &p)
	return p
}

func (g *rig) listProjects() []projectSummaryBody {
	g.t.Helper()
	rec := g.call("GET", "/projects", "")
	g.want(rec, 200, "ProjectsResponse")
	var b struct {
		Projects []projectSummaryBody `json:"projects"`
	}
	decode(g.t, rec, &b)
	return b.Projects
}

// mkdir creates a folder under a fresh temp dir and returns its absolute path.
func mkdir(t *testing.T, elems ...string) string {
	t.Helper()
	d := filepath.Join(append([]string{t.TempDir()}, elems...)...)
	if err := os.MkdirAll(d, 0o755); err != nil {
		t.Fatal(err)
	}
	return d
}

func TestCreateProject(t *testing.T) {
	g := newRig(t)
	dir := mkdir(t, "champions-draw")
	p := g.addProject(dir + string(filepath.Separator))
	if !prjID.MatchString(p.ID) || p.Name != "Champions Draw" || p.Path != dir {
		t.Fatalf("created %+v, want a prj- id, the default name and the cleaned path %q", p, dir)
	}
	if _, err := time.Parse(time.RFC3339, p.CreatedAt); err != nil {
		t.Fatalf("created_at %q: %v", p.CreatedAt, err)
	}
	if list := g.listProjects(); len(list) != 1 || list[0].projectBody != p {
		t.Fatalf("list %+v, want the created project", list)
	}
}

func TestCreateProjectWithName(t *testing.T) {
	g := newRig(t)
	if p := g.addProject(mkdir(t, "x"), "  My Thing  "); p.Name != "My Thing" {
		t.Fatalf("name %q, want it trimmed", p.Name)
	}
}

func TestCreateProjectRejects(t *testing.T) {
	g := newRig(t)
	dir := mkdir(t, "ok")
	file := filepath.Join(dir, "afile")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"no path":      `{}`,
		"empty path":   `{"path":""}`,
		"relative":     `{"path":"rel/dir"}`,
		"missing":      `{"path":` + jsonStr(filepath.Join(dir, "nope")) + `}`,
		"a file":       `{"path":` + jsonStr(file) + `}`,
		"empty name":   `{"path":` + jsonStr(dir) + `,"name":"  "}`,
		"long name":    `{"path":` + jsonStr(dir) + `,"name":"` + strings.Repeat("n", 81) + `"}`,
		"unknown key":  `{"path":` + jsonStr(dir) + `,"x":1}`,
		"path not str": `{"path":1}`,
	} {
		rec := g.call("POST", "/projects", body)
		if rec.Code != 400 {
			t.Errorf("%s: status %d, want 400 (%s)", name, rec.Code, rec.Body)
		}
	}
	if list := g.listProjects(); len(list) != 0 {
		t.Fatalf("a refused request stored %+v", list)
	}
}

func TestCreateProjectRefusesUNCOnWindows(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("UNC paths exist on Windows only")
	}
	g := newRig(t)
	for _, p := range []string{`\\server\share\dir`, `\\?\C:\dir`} {
		g.wantErr(g.call("POST", "/projects", `{"path":`+jsonStr(p)+`}`), 400, "bad_request")
	}
}

func TestCreateProjectRefusalEchoesNothing(t *testing.T) {
	st, err := events.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	var logs bytes.Buffer
	c := cfg()
	c.Log = slog.New(slog.NewTextHandler(&logs, nil))
	f := fake.New()
	g := &rig{t: t, st: st, f: f, p: f, svc: commands.New(st, f, func() time.Time { return time.Unix(0, 0) })}
	g.srv = New(c, g.svc, st, f)
	const sentinel = "sentinel-7f3a"
	missing := filepath.Join(t.TempDir(), sentinel)
	for _, body := range []string{
		`{"path":` + jsonStr(missing) + `}`,
		`{"path":"` + sentinel + `/rel"}`,
		`{"path":` + jsonStr(t.TempDir()) + `,"name":"` + sentinel + strings.Repeat("n", 90) + `"}`,
	} {
		rec := g.call("POST", "/projects", body)
		g.wantErr(rec, 400, "bad_request")
		if strings.Contains(rec.Body.String(), sentinel) {
			t.Errorf("the 400 echoes the refused value: %s", rec.Body)
		}
	}
	if strings.Contains(logs.String(), sentinel) {
		t.Errorf("the log carries the refused value: %s", logs.String())
	}
}

func TestCreateProjectDuplicateIs409(t *testing.T) {
	g := newRig(t)
	dir := mkdir(t, "Tsukuru")
	g.addProject(dir)
	again := []string{dir, dir + string(filepath.Separator)}
	if runtime.GOOS == "windows" {
		again = append(again, strings.ToLower(dir), strings.ToUpper(dir))
	}
	for _, p := range again {
		g.wantErr(g.call("POST", "/projects", `{"path":`+jsonStr(p)+`}`), 409, "project_exists")
	}
	if list := g.listProjects(); len(list) != 1 {
		t.Fatalf("%d projects, want 1", len(list))
	}
}

func TestRenameProject(t *testing.T) {
	g := newRig(t)
	p := g.addProject(mkdir(t, "a"))
	rec := g.call("PATCH", "/projects/"+p.ID, `{"name":" Renamed "}`, "Content-Type", "application/json")
	g.want(rec, 200, "Project")
	var got projectBody
	decode(t, rec, &got)
	if got.Name != "Renamed" || got.Path != p.Path || got.ID != p.ID || got.CreatedAt != p.CreatedAt {
		t.Fatalf("renamed %+v from %+v", got, p)
	}
	g.wantErr(g.call("PATCH", "/projects/"+p.ID, `{"name":""}`, "Content-Type", "application/json"), 400, "bad_request")
	g.wantErr(g.call("PATCH", "/projects/"+p.ID, `{}`, "Content-Type", "application/json"), 400, "bad_request")
	g.wantErr(g.call("PATCH", "/projects/prj-0000000000000000", `{"name":"x"}`, "Content-Type", "application/json"), 404, "unknown_project")
	if list := g.listProjects(); list[0].Name != "Renamed" {
		t.Fatalf("not stored: %+v", list)
	}
}

func TestDeleteProject(t *testing.T) {
	g := newRig(t)
	dir := mkdir(t, "a")
	p := g.addProject(dir)
	g.want(g.call("DELETE", "/projects/"+p.ID, ""), 204, "")
	g.wantErr(g.call("DELETE", "/projects/"+p.ID, ""), 404, "unknown_project")
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		t.Fatalf("the folder is gone: %v", err)
	}
	if list := g.listProjects(); len(list) != 0 {
		t.Fatalf("still listed: %+v", list)
	}
	g.addProject(dir) // registering it again is allowed
}

func TestListProjectsCounts(t *testing.T) {
	g := newRig(t)
	a := mkdir(t, "alpha")
	b := mkdir(t, "beta")
	pa, pb := g.addProject(a), g.addProject(b)
	for _, s := range []provider.Session{
		{ID: "s1", Directory: a, Provider: "claude"},
		{ID: "s2", Directory: filepath.Join(a, "web"), Provider: "claude"},
		{ID: "s3", Directory: a, Provider: "opencode"},
		{ID: "s4", Directory: b, Provider: "opencode"},
		{ID: "s5", Directory: a + "-worktrees", Provider: "claude"}, // a sibling, not inside a
		{ID: "s6", Directory: "", Provider: "claude"},
	} {
		g.f.AddSession(s)
	}
	g.ingest(sessStatus("s1", "busy"), sessStatus("s3", "idle"), sessStatus("s4", "busy"), sessStatus("s5", "busy"))
	g.ingest(asked("p1", "s2"), asked("p2", "s2"), asked("p3", "s5"))
	byID := map[string]projectSummaryBody{}
	for _, p := range g.listProjects() {
		byID[p.ID] = p
	}
	if got := byID[pa.ID]; got.Sessions["claude"] != 2 || got.Sessions["opencode"] != 1 || len(got.Sessions) != 2 || got.Waiting != 2 || got.Busy != 1 {
		t.Errorf("alpha %+v, want claude 2, opencode 1, waiting 2, busy 1", got)
	}
	if got := byID[pb.ID]; got.Sessions["opencode"] != 1 || len(got.Sessions) != 1 || got.Waiting != 0 || got.Busy != 1 {
		t.Errorf("beta %+v, want opencode 1, waiting 0, busy 1", got)
	}
}

func TestListProjectsEmpty(t *testing.T) {
	g := newRig(t)
	rec := g.call("GET", "/projects", "")
	g.want(rec, 200, "ProjectsResponse")
	if !strings.Contains(rec.Body.String(), `"projects":[]`) {
		t.Fatalf("no projects is an empty array, never null: %s", rec.Body)
	}
	g.addProject(mkdir(t, "quiet"))
	rec = g.call("GET", "/projects", "")
	if !strings.Contains(rec.Body.String(), `"sessions":{}`) {
		t.Fatalf("a project with no session has an empty sessions object: %s", rec.Body)
	}
}

func TestProjectsNeedTheToken(t *testing.T) {
	g := newRig(t)
	p := g.addProject(mkdir(t, "a"))
	for _, c := range [][2]string{{"GET", "/projects"}, {"POST", "/projects"}, {"PATCH", "/projects/" + p.ID}, {"DELETE", "/projects/" + p.ID}} {
		g.wantErr(g.call(c[0], c[1], `{}`, "Authorization", ""), 401, "unauthorized")
	}
}

type projSessionsBody struct {
	AsOf     int64 `json:"as_of_seq"`
	Sessions []struct {
		ID       string  `json:"id"`
		Provider string  `json:"provider"`
		Status   string  `json:"status"`
		Project  *string `json:"project"`
	} `json:"sessions"`
}

func (g *rig) sessionsOf(path string) projSessionsBody {
	g.t.Helper()
	rec := g.call("GET", path, "")
	g.want(rec, 200, "SessionsResponse")
	var b projSessionsBody
	decode(g.t, rec, &b)
	return b
}

func TestProjectSessions(t *testing.T) {
	g := newRig(t)
	outer := mkdir(t, "work")
	inner := filepath.Join(outer, "tsukuru")
	if err := os.MkdirAll(inner, 0o755); err != nil {
		t.Fatal(err)
	}
	po, pi := g.addProject(outer), g.addProject(inner)
	g.f.AddSession(provider.Session{ID: "s1", Directory: filepath.Join(inner, "web"), Provider: "claude"})
	g.f.AddSession(provider.Session{ID: "s2", Directory: inner, Provider: "opencode"})
	g.f.AddSession(provider.Session{ID: "s3", Directory: filepath.Join(outer, "other"), Provider: "claude"})
	g.f.AddSession(provider.Session{ID: "s4", Directory: t.TempDir(), Provider: "claude"})
	g.ingest(sessStatus("s2", "busy"))
	b := g.sessionsOf("/projects/" + pi.ID + "/sessions")
	if len(b.Sessions) != 2 || b.Sessions[0].ID != "s1" || b.Sessions[1].ID != "s2" {
		t.Fatalf("inner sessions %+v, want s1 and s2 (the deepest project wins)", b.Sessions)
	}
	if s := b.Sessions[1]; s.Provider != "opencode" || s.Status != "busy" || s.Project == nil || *s.Project != pi.ID {
		t.Fatalf("s2 %+v, want opencode, busy, project %s", s, pi.ID)
	}
	if b := g.sessionsOf("/projects/" + po.ID + "/sessions"); len(b.Sessions) != 1 || b.Sessions[0].ID != "s3" {
		t.Fatalf("outer sessions %+v, want only s3", b.Sessions)
	}
	// removing the inner project re-sorts its sessions into the outer one at once
	g.want(g.call("DELETE", "/projects/"+pi.ID, ""), 204, "")
	if b := g.sessionsOf("/projects/" + po.ID + "/sessions"); len(b.Sessions) != 3 {
		t.Fatalf("after removing the inner project: %+v, want s1 s2 s3", b.Sessions)
	}
}

func TestProjectSessionsUnknownIs404(t *testing.T) {
	g := newRig(t)
	g.wantErr(g.call("GET", "/projects/prj-0000000000000000/sessions", ""), 404, "unknown_project")
	g.wantErr(g.call("GET", "/projects/prj-0000000000000000/sessions", "", "Authorization", ""), 401, "unauthorized")
}

func TestSessionsCarryProject(t *testing.T) {
	g := newRig(t)
	dir := mkdir(t, "a")
	p := g.addProject(dir)
	g.f.AddSession(provider.Session{ID: "in", Directory: dir, Provider: "claude"})
	g.f.AddSession(provider.Session{ID: "out", Directory: dir + "-other", Provider: "claude"})
	rec := g.call("GET", "/sessions", "")
	g.want(rec, 200, "SessionsResponse")
	if !strings.Contains(rec.Body.String(), `"project":null`) {
		t.Fatalf("a session in no project carries project null: %s", rec.Body)
	}
	var b projSessionsBody
	decode(t, rec, &b)
	if len(b.Sessions) != 2 || b.Sessions[0].Project == nil || *b.Sessions[0].Project != p.ID || b.Sessions[1].Project != nil {
		t.Fatalf("sessions %+v, want in → %s and out → null", b.Sessions, p.ID)
	}
}

func TestApprovalsCarryProject(t *testing.T) {
	g := newRig(t)
	dir := mkdir(t, "a")
	p := g.addProject(dir)
	g.f.AddSession(provider.Session{ID: "in", Directory: filepath.Join(dir, "sub"), Provider: "claude"})
	g.f.AddSession(provider.Session{ID: "out", Directory: t.TempDir(), Provider: "claude"})
	g.ingest(asked("p1", "in"), asked("p2", "out"), asked("p3", "unlisted"))
	read := func() map[string]*string {
		rec := g.call("GET", "/approvals", "")
		g.want(rec, 200, "ApprovalsResponse")
		var b struct {
			Approvals []struct {
				PermissionID string  `json:"permission_id"`
				Project      *string `json:"project"`
			} `json:"approvals"`
		}
		decode(t, rec, &b)
		out := map[string]*string{}
		for _, a := range b.Approvals {
			out[a.PermissionID] = a.Project
		}
		return out
	}
	got := read()
	if len(got) != 3 || got["p1"] == nil || *got["p1"] != p.ID || got["p2"] != nil || got["p3"] != nil {
		t.Fatalf("approvals %v, want p1 → %s and p2, p3 → null (Other folders), none hidden", got, p.ID)
	}
	// a failed listing never hides an approval: every project is null
	g.f.SessionsErr = errors.New("boom")
	if got := read(); len(got) != 3 || got["p1"] != nil {
		t.Fatalf("with the listing down: %v, want all three with project null", got)
	}
}
