package api

import (
	"bytes"
	"context"
	"log/slog"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"tsukuru/node/internal/commands"
	"tsukuru/node/internal/events"
	"tsukuru/node/internal/folders"
	"tsukuru/node/internal/provider/fake"
)

type dirsBody struct {
	Path    *string `json:"path"`
	Parent  *string `json:"parent"`
	Entries []struct {
		Name      string  `json:"name"`
		Path      string  `json:"path"`
		Git       bool    `json:"git"`
		ProjectID *string `json:"project_id"`
	} `json:"entries"`
	Truncated bool `json:"truncated"`
}

func dirsPath(p string) string { return "/fs/dirs?path=" + url.QueryEscape(p) }

func (g *rig) dirs(p string) dirsBody {
	g.t.Helper()
	rec := g.call("GET", dirsPath(p), "")
	g.want(rec, 200, "DirsResponse")
	var b dirsBody
	decode(g.t, rec, &b)
	return b
}

func TestDirsRoots(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home folder here")
	}
	g := newRig(t)
	rec := g.call("GET", "/fs/dirs", "")
	g.want(rec, 200, "DirsResponse")
	var b dirsBody
	decode(t, rec, &b)
	if b.Path != nil || b.Parent != nil || b.Truncated || len(b.Entries) < 2 || b.Entries[0].Path != filepath.Clean(home) {
		t.Fatalf("roots %+v, want path and parent null, home first, then the volumes", b)
	}
}

func TestDirsLists(t *testing.T) {
	g := newRig(t)
	d := mkdir(t, "browse")
	for _, n := range []string{"b", "A", "repo/.git"} {
		if err := os.MkdirAll(filepath.Join(d, n), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(d, "file-sentinel.txt"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	b := g.dirs(d)
	if b.Path == nil || *b.Path != d || b.Parent == nil || *b.Parent != filepath.Dir(d) || b.Truncated {
		t.Fatalf("listing %+v, want path %q and its parent", b, d)
	}
	var got []string
	for _, e := range b.Entries {
		got = append(got, e.Name)
		if e.Path != filepath.Join(d, e.Name) || e.Git != (e.Name == "repo") || e.ProjectID != nil {
			t.Errorf("entry %+v", e)
		}
	}
	if strings.Join(got, ",") != "A,b,repo" {
		t.Fatalf("names %v, want the folders only, sorted", got)
	}
	vol := filepath.VolumeName(d) + string(filepath.Separator)
	if r := g.dirs(vol); r.Parent != nil || r.Path == nil || *r.Path != vol {
		t.Fatalf("a volume root has no parent: %+v", r)
	}
}

func TestDirsProjectID(t *testing.T) {
	g := newRig(t)
	parent := mkdir(t, "parent")
	proj := filepath.Join(parent, "proj")
	if err := os.MkdirAll(filepath.Join(proj, "child"), 0o755); err != nil {
		t.Fatal(err)
	}
	p := g.addProject(proj)
	b := g.dirs(parent)
	if len(b.Entries) != 1 || b.Entries[0].ProjectID == nil || *b.Entries[0].ProjectID != p.ID {
		t.Fatalf("entries %+v, want proj to carry %s", b.Entries, p.ID)
	}
	if c := g.dirs(proj); len(c.Entries) != 1 || c.Entries[0].ProjectID != nil {
		t.Fatalf("a child of a project is not that project: %+v", c.Entries)
	}
	if runtime.GOOS == "windows" {
		if u := g.dirs(strings.ToUpper(parent)); len(u.Entries) != 1 || u.Entries[0].ProjectID == nil {
			t.Fatalf("another spelling of the parent still marks the project: %+v", u.Entries)
		}
	}
}

func TestDirsRejects(t *testing.T) {
	g := newRig(t)
	d := mkdir(t, "x")
	file := filepath.Join(d, "f.txt")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	bad := []string{dirsPath(""), dirsPath("rel/dir"), dirsPath(d) + "&path=" + url.QueryEscape(d)}
	if runtime.GOOS == "windows" {
		bad = append(bad, dirsPath(`\\server\share\dir`), dirsPath(`\\?\C:\dir`), dirsPath(`C:dir`))
	}
	for _, p := range bad {
		g.wantErr(g.call("GET", p, ""), 400, "bad_request")
	}
	for _, p := range []string{filepath.Join(d, "nope"), file} {
		g.wantErr(g.call("GET", dirsPath(p), ""), 404, "unknown_folder")
	}
}

func TestDirsRefusalEchoesNothing(t *testing.T) {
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
	const sentinel = "sentinel-5d0e"
	d := mkdir(t, sentinel+"-dir")
	if err := os.WriteFile(filepath.Join(d, sentinel+".txt"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{filepath.Join(d, "missing"), filepath.Join(d, sentinel+".txt"), sentinel + "/rel"} {
		rec := g.call("GET", dirsPath(p), "")
		if rec.Code != 400 && rec.Code != 404 {
			t.Fatalf("status %d for a refused path", rec.Code)
		}
		if strings.Contains(rec.Body.String(), sentinel) {
			t.Errorf("the error echoes the path: %s", rec.Body)
		}
	}
	g.dirs(d) // a good listing logs nothing of its query either
	if !strings.Contains(logs.String(), "/fs/dirs") {
		t.Fatalf("the request log did not record the route: %s", logs.String())
	}
	if strings.Contains(logs.String(), sentinel) {
		t.Errorf("the log carries the path: %s", logs.String())
	}
}

func TestDirsNeedTheToken(t *testing.T) {
	g := newRig(t)
	for _, p := range []string{"/fs/dirs", dirsPath(t.TempDir())} {
		g.wantErr(g.call("GET", p, "", "Authorization", ""), 401, "unauthorized")
	}
}

func TestDirsBusyIs503(t *testing.T) {
	g := newRig(t)
	h := newHandlers(cfg(), g.svc, g.st, g.p)
	h.fsg = folders.NewGate(1, 10*time.Millisecond)
	release := make(chan struct{})
	defer close(release)
	h.fsg.Run(context.Background(), func() { <-release }) // holds the only slot
	for _, p := range []string{"/fs/dirs", dirsPath(t.TempDir())} {
		rec := httptest.NewRecorder()
		h.dirs(rec, httptest.NewRequest("GET", base+"/api/v1"+p, nil))
		g.wantErr(rec, 503, "folder_busy")
	}
}
