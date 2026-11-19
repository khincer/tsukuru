package folders

import (
	"os"
	"path/filepath"
	"testing"
)

func TestGitRootLifts(t *testing.T) {
	repo := mk(t, t.TempDir(), "repo")
	mk(t, repo, ".git")
	deep := mk(t, repo, "web", "src")
	if got, ok := GitRoot(deep); !ok || got != repo {
		t.Fatalf("GitRoot(%q) = %q, %v; want %q, true", deep, got, ok, repo)
	}
	if got, ok := GitRoot(repo); !ok || got != repo {
		t.Fatalf("GitRoot of the repo itself = %q, %v", got, ok)
	}
}

func TestGitRootNearestWins(t *testing.T) {
	outer := mk(t, t.TempDir(), "outer")
	mk(t, outer, ".git")
	inner := mk(t, outer, "vendor", "inner")
	mk(t, inner, ".git")
	if got, _ := GitRoot(filepath.Join(inner)); got != inner {
		t.Fatalf("GitRoot = %q, want the nearest repository %q", got, inner)
	}
}

func TestGitRootNone(t *testing.T) {
	d := mk(t, t.TempDir(), "plain", "sub")
	if HasGit(filepath.VolumeName(d) + string(filepath.Separator)) {
		t.Skip("the volume root of the temp dir is itself a repository")
	}
	for p := filepath.Dir(d); p != filepath.Dir(p); p = filepath.Dir(p) {
		if HasGit(p) {
			t.Skip("an ancestor of the temp dir is a repository")
		}
	}
	if got, ok := GitRoot(d); ok || got != d {
		t.Fatalf("GitRoot = %q, %v; want the folder itself and false", got, ok)
	}
}

func TestGitRootWorktreeFile(t *testing.T) {
	wt := mk(t, t.TempDir(), "wt")
	touch(t, wt, ".git")
	if got, ok := GitRoot(mk(t, wt, "pkg")); !ok || got != wt {
		t.Fatalf("GitRoot = %q, %v; want the worktree %q", got, ok, wt)
	}
}

func TestRootsHasHomeAndAVolume(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home folder here")
	}
	rs := Roots()
	if len(rs) < 2 || rs[0].Path != filepath.Clean(home) || rs[0].Name != filepath.Base(home) {
		t.Fatalf("roots %+v, want home first then at least one volume", rs)
	}
	for _, r := range rs[1:] {
		if !filepath.IsAbs(r.Path) || filepath.Dir(r.Path) != r.Path || r.Name != r.Path {
			t.Errorf("root %+v is not a volume root named by its path", r)
		}
	}
}

func TestRemoteLocalDrive(t *testing.T) {
	if Remote(t.TempDir()) {
		t.Fatal("the temp dir is reported as a network drive")
	}
}
