package folders

import (
	"os"
	"path/filepath"
)

// GitRoot returns the nearest of dir and its ancestors that holds .git, up to and including
// the volume root, so a session in repo\web suggests repo. With none, it returns dir, false.
func GitRoot(dir string) (string, bool) {
	for p := dir; ; p = filepath.Dir(p) {
		if HasGit(p) {
			return p, true
		}
		if filepath.Dir(p) == p {
			return dir, false
		}
	}
}

// Roots lists where browsing starts: the user's home folder, when there is one, then the
// volume roots (on Windows the local drives, never a network drive). Each is named by its
// path except home, which is named by its folder.
func Roots() []Entry {
	var out []Entry
	if home, err := os.UserHomeDir(); err == nil {
		home = filepath.Clean(home)
		if fi, err := os.Stat(home); err == nil && fi.IsDir() {
			out = append(out, Entry{Name: filepath.Base(home), Path: home, Git: HasGit(home)})
		}
	}
	for _, v := range volumes() {
		out = append(out, Entry{Name: v, Path: v, Git: HasGit(v)})
	}
	return out
}
