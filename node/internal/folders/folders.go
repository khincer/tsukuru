// Package folders holds every disk read the folder browser and the project suggestions make:
// the subfolders of one folder, the .git test, the repository root of a folder, the top-level
// roots and a Gate that bounds how long and how many reads run. Paths reach it already cleaned
// by projects.Clean. File names are read by the OS directory call but never leave the package.
package folders

import (
	"cmp"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// MaxEntries is the most entries one listing returns.
const MaxEntries = 500

// batch is how many directory entries are read per call, so a huge folder is never held whole.
const batch = 256

// ErrNotFolder is a path that is missing, not a folder, or unreadable. Its text never carries
// the path, so a caller cannot tell a file from a forbidden folder either.
var ErrNotFolder = errors.New("folders: not a folder")

// Entry is one listed folder. Git is true when it holds .git; it is always false for a link.
type Entry struct {
	Name, Path string
	Git        bool
}

// List returns the subfolders of dir, sorted by name (case-insensitive, then byte order) and
// cut to MaxEntries; the bool reports the cut. Nothing inside an entry is read except an Lstat
// of its .git. A symlink or junction is kept only when its target is a folder and is never
// tested for .git, so a link cannot make the Node probe the folder it points at.
func List(dir string) ([]Entry, bool, error) {
	f, err := os.Open(dir)
	if err != nil {
		return nil, false, ErrNotFolder
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.IsDir() {
		return nil, false, ErrNotFolder
	}
	type kept struct {
		name string
		link bool
	}
	var ks []kept
	for {
		des, err := f.ReadDir(batch)
		for _, de := range des {
			t := de.Type()
			switch {
			case t&(fs.ModeSymlink|fs.ModeIrregular) != 0:
				if fi, err := os.Stat(filepath.Join(dir, de.Name())); err == nil && fi.IsDir() {
					ks = append(ks, kept{de.Name(), true})
				}
			case t.IsDir():
				ks = append(ks, kept{de.Name(), false})
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, false, ErrNotFolder
		}
	}
	slices.SortFunc(ks, func(a, b kept) int {
		return cmp.Or(strings.Compare(strings.ToLower(a.name), strings.ToLower(b.name)), strings.Compare(a.name, b.name))
	})
	truncated := len(ks) > MaxEntries
	if truncated {
		ks = ks[:MaxEntries]
	}
	out := make([]Entry, len(ks))
	for i, k := range ks {
		p := filepath.Join(dir, k.name)
		out[i] = Entry{Name: k.name, Path: p, Git: !k.link && HasGit(p)}
	}
	return out, truncated, nil
}

// HasGit reports whether dir holds .git: a folder, or the file a worktree uses. The .git
// itself is Lstat'ed, never followed or read.
func HasGit(dir string) bool {
	_, err := os.Lstat(filepath.Join(dir, ".git"))
	return err == nil
}
