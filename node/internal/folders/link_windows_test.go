package folders

import (
	"os/exec"
	"path/filepath"
	"testing"
)

func TestListJunctionNotFollowedForGit(t *testing.T) {
	d := t.TempDir()
	repo := mk(t, d, "real-repo")
	mk(t, repo, ".git")
	list := mk(t, d, "list")
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", filepath.Join(list, "junction"), repo).CombinedOutput(); err != nil {
		t.Skipf("mklink /J failed: %v %s", err, out)
	}
	es, _, err := List(list)
	if err != nil {
		t.Fatal(err)
	}
	if len(es) != 1 || es[0].Name != "junction" || es[0].Git {
		t.Fatalf("entries %+v, want the junction listed by name with git false", es)
	}
}
