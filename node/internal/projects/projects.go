// Package projects holds the path rules of a registered project folder and the membership
// rule that sorts provider sessions into projects. It touches no disk and no database: the
// caller stats the folder and stores the row.
package projects

import (
	"errors"
	"path/filepath"
	"runtime"
	"strings"
	"unicode"
	"unicode/utf8"
)

// MaxName is the longest project name, in runes, after trimming.
const MaxName = 80

// ErrNotAbsolute is returned by Clean for an empty or relative path, and on Windows for a UNC
// or device path. Its text never carries the path.
var ErrNotAbsolute = errors.New("projects: path is not absolute")

// Clean returns the cleaned form of an absolute path. A relative path is refused rather than
// resolved: the Node's working directory means nothing to a remote client. On Windows only a
// drive-letter path is accepted: a UNC or device path (\\host\share, \\?\C:) would have the
// Node open a network share, or reach past path cleaning.
func Clean(p string) (string, error) {
	if p == "" || !filepath.IsAbs(p) {
		return "", ErrNotAbsolute
	}
	if v := filepath.VolumeName(p); runtime.GOOS == "windows" && (len(v) != 2 || v[1] != ':') {
		return "", ErrNotAbsolute
	}
	return filepath.Clean(p), nil
}

// Key is the comparison key of a path on this OS: cleaned (no trailing separator except on a
// root) and, on Windows, lowercased, so two spellings of one folder are one project.
func Key(p string) string { return keyFor(runtime.GOOS, p) }

func keyFor(goos, p string) string {
	k := filepath.Clean(p)
	if goos == "windows" {
		k = strings.ToLower(k)
	}
	return k
}

// DefaultName derives a readable name from the folder name: dashes and underscores become
// spaces and each word starts upper-case ("champions-draw" is "Champions Draw"). A root, or a
// folder name with no word in it, is "Project".
func DefaultName(p string) string {
	base := strings.Trim(filepath.Base(p), `/\`)
	if strings.HasSuffix(base, ":") { // a bare volume such as "C:"
		base = ""
	}
	words := strings.Fields(strings.Map(func(r rune) rune {
		if r == '-' || r == '_' {
			return ' '
		}
		return r
	}, base))
	for i, w := range words {
		r, n := utf8.DecodeRuneInString(w)
		words[i] = string(unicode.ToUpper(r)) + w[n:]
	}
	name := strings.Join(words, " ")
	if utf8.RuneCountInString(name) > MaxName {
		name = strings.TrimSpace(string([]rune(name)[:MaxName]))
	}
	if name == "" {
		return "Project"
	}
	return name
}

// ValidName trims s and reports whether it is 1 to MaxName runes.
func ValidName(s string) (string, bool) {
	s = strings.TrimSpace(s)
	n := utf8.RuneCountInString(s)
	return s, utf8.ValidString(s) && n >= 1 && n <= MaxName
}

// Root is a registered project as membership needs it: its id and its path key.
type Root struct{ ID, Key string }

// Match returns the id of the project dir belongs to: the deepest root whose key is dir's key
// or a whole-segment prefix of it, so "projects\tsukuru-worktrees" is not inside
// "projects\tsukuru". A relative or empty dir belongs to no project.
func Match(roots []Root, dir string) (string, bool) {
	if dir == "" || !filepath.IsAbs(dir) {
		return "", false
	}
	k := Key(dir)
	best, bestLen := "", -1
	for _, r := range roots {
		if inside(k, r.Key) && len(r.Key) > bestLen {
			best, bestLen = r.ID, len(r.Key)
		}
	}
	return best, bestLen >= 0
}

// inside reports whether key k is root or below it, on separator boundaries.
func inside(k, root string) bool {
	if !strings.HasPrefix(k, root) {
		return false
	}
	if len(k) == len(root) || strings.HasSuffix(root, string(filepath.Separator)) {
		return true
	}
	return k[len(root)] == filepath.Separator
}
