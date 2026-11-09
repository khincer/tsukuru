package api

import (
	"bytes"
	"encoding/json"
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
