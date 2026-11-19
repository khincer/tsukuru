package folders

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func mk(t *testing.T, elems ...string) string {
	t.Helper()
	d := filepath.Join(elems...)
	if err := os.MkdirAll(d, 0o755); err != nil {
		t.Fatal(err)
	}
	return d
}

func touch(t *testing.T, elems ...string) string {
	t.Helper()
	f := filepath.Join(elems...)
	if err := os.WriteFile(f, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	return f
}

func names(es []Entry) []string {
	out := make([]string, len(es))
	for i, e := range es {
		out[i] = e.Name
	}
	return out
}

func TestListFoldersOnly(t *testing.T) {
	d := t.TempDir()
	mk(t, d, "beta")
	mk(t, d, "Alpha")
	mk(t, d, "gamma")
	touch(t, d, "secret-file.txt")
	touch(t, d, "aaa.txt")
	es, truncated, err := List(d)
	if err != nil || truncated {
		t.Fatalf("List: %v, truncated %v", err, truncated)
	}
	if got := strings.Join(names(es), ","); got != "Alpha,beta,gamma" {
		t.Fatalf("names %q, want the folders only, sorted case-insensitively", got)
	}
	for _, e := range es {
		if e.Path != filepath.Join(d, e.Name) {
			t.Errorf("entry %+v: path is not the folder joined with the name", e)
		}
	}
}

func TestListMarksGit(t *testing.T) {
	d := t.TempDir()
	mk(t, d, "repo", ".git")
	mk(t, d, "worktree")
	touch(t, d, "worktree", ".git") // a worktree's .git is a file
	mk(t, d, "plain")
	es, _, err := List(d)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"plain": false, "repo": true, "worktree": true}
	for _, e := range es {
		if e.Git != want[e.Name] {
			t.Errorf("%s: git %v, want %v", e.Name, e.Git, want[e.Name])
		}
	}
	if !HasGit(filepath.Join(d, "repo")) || HasGit(filepath.Join(d, "plain")) {
		t.Fatal("HasGit disagrees with List")
	}
}

func TestListCaps(t *testing.T) {
	d := t.TempDir()
	for i := range MaxEntries + 3 {
		mk(t, d, fmt.Sprintf("d%04d", i))
	}
	es, truncated, err := List(d)
	if err != nil || !truncated || len(es) != MaxEntries {
		t.Fatalf("%d entries, truncated %v, err %v; want %d, true", len(es), truncated, err, MaxEntries)
	}
	if es[0].Name != "d0000" || es[MaxEntries-1].Name != fmt.Sprintf("d%04d", MaxEntries-1) {
		t.Fatalf("the cut keeps the first names in order: %s … %s", es[0].Name, es[MaxEntries-1].Name)
	}
	for i := MaxEntries; i < MaxEntries+3; i++ {
		os.Remove(filepath.Join(d, fmt.Sprintf("d%04d", i)))
	}
	if es, truncated, _ = List(d); truncated || len(es) != MaxEntries {
		t.Fatalf("exactly %d folders: %d entries, truncated %v", MaxEntries, len(es), truncated)
	}
}

func TestListMissingAndFile(t *testing.T) {
	d := t.TempDir()
	const sentinel = "sentinel-91c2"
	for _, p := range []string{filepath.Join(d, sentinel), touch(t, d, sentinel+".txt")} {
		_, _, err := List(p)
		if !errors.Is(err, ErrNotFolder) {
			t.Fatalf("List(%q) = %v, want ErrNotFolder", p, err)
		}
		if strings.Contains(err.Error(), sentinel) {
			t.Fatalf("the error names the path: %v", err)
		}
	}
}

func TestListLinkNotFollowedForGit(t *testing.T) {
	d := t.TempDir()
	repo := mk(t, d, "real-repo")
	mk(t, repo, ".git")
	list := mk(t, d, "list")
	if err := os.Symlink(repo, filepath.Join(list, "link")); err != nil {
		t.Skipf("symlinks unavailable here: %v", err)
	}
	es, _, err := List(list)
	if err != nil {
		t.Fatal(err)
	}
	if len(es) != 1 || es[0].Name != "link" || es[0].Git {
		t.Fatalf("entries %+v, want the link listed by name with git false", es)
	}
}

func TestListLinkToFileHidden(t *testing.T) {
	d := t.TempDir()
	f := touch(t, d, "target.txt")
	list := mk(t, d, "list")
	if err := os.Symlink(f, filepath.Join(list, "filelink")); err != nil {
		t.Skipf("symlinks unavailable here: %v", err)
	}
	if err := os.Symlink(filepath.Join(d, "gone"), filepath.Join(list, "dangling")); err != nil {
		t.Fatal(err)
	}
	es, _, err := List(list)
	if err != nil || len(es) != 0 {
		t.Fatalf("entries %+v (%v), want a link to a file and a dangling link hidden", es, err)
	}
}
