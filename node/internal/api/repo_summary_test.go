package api

import (
	"bytes"
	"log/slog"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// repoBody mirrors RepoSummary; pointers tell an absent field from a zero one.
type repoBody struct {
	Git      bool    `json:"git"`
	Origin   *string `json:"origin"`
	Branch   *string `json:"branch"`
	Base     *string `json:"base"`
	Ahead    *int    `json:"ahead"`
	Behind   *int    `json:"behind"`
	Identity *struct {
		Name  *string `json:"name"`
		Email *string `json:"email"`
	} `json:"identity"`
	GitHubUser *string `json:"github_user"`
	Stashes    *int    `json:"stashes"`
	Tags       *string `json:"tags"`
	LastCommit *struct {
		Hash    string `json:"hash"`
		Subject string `json:"subject"`
		Author  string `json:"author"`
		Time    string `json:"time"`
	} `json:"last_commit"`
}

// repoEnv makes every git call of the test, the fixture's and the handler's, read one known global
// config instead of the machine's, and no system config at all.
func repoEnv(t *testing.T, global string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(p, []byte(global), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", p)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
}

const repoGlobal = "[user]\n\tname = Ada Global\n\temail = ada@example.com\n[init]\n\tdefaultBranch = trunk\n"

func (g *rig) repoOf(dir string) (repoBody, *httptest.ResponseRecorder) {
	g.t.Helper()
	p := g.addProject(dir)
	rec := g.call("GET", "/projects/"+p.ID+"/repo", "")
	g.want(rec, 200, "RepoSummary")
	var b repoBody
	decode(g.t, rec, &b)
	return b, rec
}

func commitFile(t *testing.T, dir, name, body, msg string) {
	t.Helper()
	writeFile(t, dir, name, body)
	gitIn(t, dir, "add", "--", name)
	gitIn(t, dir, "commit", "-m", msg)
}

func eq[T comparable](got *T, want T) bool { return got != nil && *got == want }

func TestRepoSummary(t *testing.T) {
	repoEnv(t, repoGlobal)
	root := t.TempDir()
	remote, work, other := filepath.Join(root, "remote.git"), filepath.Join(root, "work"), filepath.Join(root, "other")
	gitIn(t, root, "init", "--bare", "-b", "main", remote)
	gitIn(t, root, "init", "-b", "main", work)
	commitFile(t, work, "a.txt", "a\n", "first")
	gitIn(t, work, "tag", "v0.1")
	gitIn(t, work, "remote", "add", "origin", remote)
	gitIn(t, work, "push", "-u", "origin", "main")
	gitIn(t, root, "clone", remote, other)
	commitFile(t, other, "b.txt", "b\n", "theirs")
	gitIn(t, other, "push", "origin", "main")
	gitIn(t, work, "fetch", "origin")
	commitFile(t, work, "c.txt", "c\n", "add the c file")
	gitIn(t, work, "tag", "v0.2")
	writeFile(t, work, "a.txt", "a\nchanged\n")
	gitIn(t, work, "stash")
	gitIn(t, work, "config", "user.name", "Ada Local") // the repository's own identity wins

	b, _ := newRig(t).repoOf(work)
	if !b.Git {
		t.Fatal("a work tree is git: true")
	}
	if !eq(b.Branch, "main") || !eq(b.Base, "origin/main") {
		t.Errorf("branch %v base %v, want main and origin/main", b.Branch, b.Base)
	}
	if !eq(b.Ahead, 1) || !eq(b.Behind, 1) {
		t.Errorf("ahead %v behind %v, want 1 and 1", b.Ahead, b.Behind)
	}
	if b.Identity == nil || !eq(b.Identity.Name, "Ada Local") || !eq(b.Identity.Email, "ada@example.com") {
		t.Errorf("identity = %+v", b.Identity)
	}
	if !eq(b.Stashes, 1) || !eq(b.Tags, "v0.2") {
		t.Errorf("stashes %v tags %v, want 1 and v0.2", b.Stashes, b.Tags)
	}
	if b.Origin == nil || *b.Origin == "" {
		t.Errorf("origin is missing")
	}
	c := b.LastCommit
	if c == nil || c.Subject != "add the c file" || c.Author != "t" || len(c.Hash) < 7 {
		t.Fatalf("last_commit = %+v", c)
	}
	if _, err := time.Parse(time.RFC3339, c.Time); err != nil || !strings.HasSuffix(c.Time, "Z") {
		t.Errorf("time %q is not RFC 3339 UTC", c.Time)
	}
}

func TestRepoSummaryNoUpstream(t *testing.T) {
	repoEnv(t, repoGlobal)
	dir := t.TempDir()
	gitIn(t, dir, "init", "-b", "feature")
	commitFile(t, dir, "a.txt", "a\n", "first")
	b, _ := newRig(t).repoOf(dir)
	if !eq(b.Branch, "feature") || !eq(b.Base, "trunk") {
		t.Errorf("branch %v base %v, want feature and trunk (init.defaultBranch)", b.Branch, b.Base)
	}
	if b.Ahead != nil || b.Behind != nil || b.Origin != nil || b.Tags != nil {
		t.Errorf("no upstream, origin or tag: %+v", b)
	}
	if !eq(b.Stashes, 0) {
		t.Errorf("stashes %v, want 0", b.Stashes)
	}
}

func TestRepoSummaryNoBase(t *testing.T) {
	repoEnv(t, "")
	dir := t.TempDir()
	gitIn(t, dir, "init", "-b", "main")
	b, _ := newRig(t).repoOf(dir)
	if b.Base != nil || b.Identity != nil {
		t.Errorf("no upstream, no init.defaultBranch, no identity: %+v", b)
	}
}

func TestRepoSummaryEmptyRepo(t *testing.T) {
	repoEnv(t, repoGlobal)
	dir := t.TempDir()
	gitIn(t, dir, "init", "-b", "main")
	b, _ := newRig(t).repoOf(dir)
	if !b.Git || !eq(b.Branch, "main") || !eq(b.Stashes, 0) {
		t.Errorf("an unborn branch is still a repository: %+v", b)
	}
	if b.LastCommit != nil || b.Tags != nil || b.Ahead != nil {
		t.Errorf("no commit yet: %+v", b)
	}
}

func TestRepoSummaryDetachedHead(t *testing.T) {
	repoEnv(t, repoGlobal)
	dir := t.TempDir()
	gitIn(t, dir, "init", "-b", "main")
	commitFile(t, dir, "a.txt", "a\n", "first")
	commitFile(t, dir, "b.txt", "b\n", "second")
	gitIn(t, dir, "switch", "--detach", "HEAD~1")
	b, _ := newRig(t).repoOf(dir)
	if b.Branch != nil || b.Ahead != nil {
		t.Errorf("a detached HEAD has no branch: %+v", b)
	}
	if b.LastCommit == nil || b.LastCommit.Subject != "first" {
		t.Errorf("last_commit is HEAD's: %+v", b.LastCommit)
	}
}

func TestRepoSummaryNotARepo(t *testing.T) {
	_, rec := newRig(t).repoOf(t.TempDir())
	if got := strings.TrimSpace(rec.Body.String()); got != `{"git":false}` {
		t.Fatalf("body %s, want only git false", got)
	}
}

func TestRepoSummaryUnknownProject(t *testing.T) {
	g := newRig(t)
	g.wantErr(g.call("GET", "/projects/prj-0000000000000000/repo", ""), 404, "unknown_project")
}

func TestRepoSummaryWithoutGitIs503(t *testing.T) {
	g := newRig(t)
	p := g.addProject(mkdir(t, "SECRET-DIR"))
	t.Setenv("PATH", "")
	rec := g.call("GET", "/projects/"+p.ID+"/repo", "")
	g.wantErr(rec, 503, "git_unavailable")
	if strings.Contains(rec.Body.String(), "SECRET") {
		t.Fatalf("the 503 body leaks a path: %s", rec.Body)
	}
}

// The sentinel stands for a token in the remote URL: it must reach neither the answer nor the log.
func TestRepoSummaryOriginSentinel(t *testing.T) {
	repoEnv(t, repoGlobal)
	const s = "s3cr3tSENTINEL"
	for _, remote := range []string{
		"https://x-access-token:" + s + "@github.com/o/r.git",
		"https://" + s + "@github.com/o/r.git?t=" + s + "#" + s,
		"u:" + s + "@github.com:o/r.git",
	} {
		dir := t.TempDir()
		gitIn(t, dir, "init", "-b", "main")
		commitFile(t, dir, "a.txt", "a\n", "first")
		gitIn(t, dir, "remote", "add", "origin", remote)
		var logs bytes.Buffer
		g := newRig(t)
		c := cfg()
		c.Log = slog.New(slog.NewTextHandler(&logs, nil))
		g.srv = New(c, g.svc, g.st, g.p)
		b, rec := g.repoOf(dir)
		if b.Origin == nil || !strings.Contains(*b.Origin, "github.com") {
			t.Errorf("origin %v, want the host kept", b.Origin)
		}
		for where, text := range map[string]string{"body": rec.Body.String(), "log": logs.String()} {
			if strings.Contains(text, s) {
				t.Errorf("%s carries the credential of %q: %s", where, remote, text)
			}
		}
	}
}

func TestRepoSummaryNeedsTheToken(t *testing.T) {
	g := newRig(t)
	p := g.addProject(t.TempDir())
	g.wantErr(g.call("GET", "/projects/"+p.ID+"/repo", "", "Authorization", ""), 401, "unauthorized")
}
