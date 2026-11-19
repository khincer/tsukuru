package projects

import (
	"errors"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"unicode/utf8"
)

// abs builds an absolute path on the running OS from its elements.
func abs(elems ...string) string {
	root := "/"
	if runtime.GOOS == "windows" {
		root = `C:\`
	}
	return filepath.Join(append([]string{root}, elems...)...)
}

func TestCleanRejectsRelative(t *testing.T) {
	for _, p := range []string{"", "rel", filepath.Join("a", "b"), "."} {
		if _, err := Clean(p); !errors.Is(err, ErrNotAbsolute) {
			t.Errorf("Clean(%q) = %v, want ErrNotAbsolute", p, err)
		}
	}
}

func TestCleanCleans(t *testing.T) {
	in := abs("a", "b") + string(filepath.Separator) + ".." + string(filepath.Separator) + "c" + string(filepath.Separator)
	got, err := Clean(in)
	if err != nil || got != abs("a", "c") {
		t.Fatalf("Clean(%q) = %q, %v, want %q", in, got, err, abs("a", "c"))
	}
}

func TestKeyFoldsCaseOnWindows(t *testing.T) {
	// no trailing separator here: on a non-Windows host `\` is not one, so Clean keeps it
	if a, b := keyFor("windows", `C:\Users\X\Tsukuru`), keyFor("windows", `c:\users\x\tsukuru`); a != b {
		t.Errorf("windows keys differ: %q vs %q", a, b)
	}
	if a, b := keyFor("linux", "/A"), keyFor("linux", "/a"); a == b {
		t.Errorf("linux keys fold case: %q", a)
	}
	// cleaning follows the host's separator; only the case fold follows goos
	if got := keyFor("linux", filepath.FromSlash("/a/b/")); got != filepath.FromSlash("/a/b") {
		t.Errorf("trailing separator kept: %q", got)
	}
	if got := keyFor("linux", filepath.FromSlash("/")); got != filepath.FromSlash("/") {
		t.Errorf("root key %q, want the root", got)
	}
	if got := Key(abs("A")); runtime.GOOS == "windows" && got != strings.ToLower(abs("A")) {
		t.Errorf("Key on windows %q, want lowercased", got)
	}
}

func TestDefaultName(t *testing.T) {
	long := strings.Repeat("a", 100)
	for in, want := range map[string]string{
		abs("p", "champions-draw"): "Champions Draw",
		abs("p", "tsukuru"):        "Tsukuru",
		abs("p", "my__app-v2"):     "My App V2",
		abs("p", "ünïcode_name"):   "Ünïcode Name",
		abs("p", long):             "A" + strings.Repeat("a", 79),
		abs():                      "Project",
		abs("p", "---"):            "Project",
	} {
		if got := DefaultName(in); got != want {
			t.Errorf("DefaultName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestValidName(t *testing.T) {
	if got, ok := ValidName("  x  "); !ok || got != "x" {
		t.Errorf(`ValidName("  x  ") = %q, %v`, got, ok)
	}
	for _, s := range []string{"", "   ", strings.Repeat("é", 81)} {
		if _, ok := ValidName(s); ok {
			t.Errorf("ValidName(%d runes) accepted", utf8.RuneCountInString(s))
		}
	}
	if got, ok := ValidName(strings.Repeat("é", 80)); !ok || utf8.RuneCountInString(got) != 80 {
		t.Errorf("80 runes refused")
	}
}

func roots(pairs ...string) []Root {
	var out []Root
	for i := 0; i < len(pairs); i += 2 {
		out = append(out, Root{ID: pairs[i], Key: Key(pairs[i+1])})
	}
	return out
}

func TestMatchIsBySegment(t *testing.T) {
	rs := roots("prj-a", abs("p", "tsukuru"))
	for dir, want := range map[string]bool{
		abs("p", "tsukuru"):                  true,
		abs("p", "tsukuru", "web"):           true,
		abs("p", "tsukuru-worktrees"):        false,
		abs("p", "tsukuru-worktrees", "one"): false,
		abs("p"):                             false,
	} {
		id, ok := Match(rs, dir)
		if ok != want || (ok && id != "prj-a") {
			t.Errorf("Match(%q) = %q, %v, want %v", dir, id, ok, want)
		}
	}
}

func TestMatchDeepestWins(t *testing.T) {
	rs := roots("prj-outer", abs("p"), "prj-inner", abs("p", "tsukuru"))
	if id, _ := Match(rs, abs("p", "tsukuru", "web")); id != "prj-inner" {
		t.Errorf("deepest: got %q", id)
	}
	if id, _ := Match(rs, abs("p", "other")); id != "prj-outer" {
		t.Errorf("outer: got %q", id)
	}
}

func TestMatchDriveRoot(t *testing.T) {
	rs := roots("prj-root", abs())
	if id, ok := Match(rs, abs("anything", "deep")); !ok || id != "prj-root" {
		t.Errorf("root project: got %q, %v", id, ok)
	}
}

func TestMatchRelativeDirNever(t *testing.T) {
	rs := roots("prj-root", abs())
	for _, dir := range []string{"", "rel", filepath.Join("a", "b")} {
		if id, ok := Match(rs, dir); ok {
			t.Errorf("Match(%q) = %q, want no match", dir, id)
		}
	}
}

func TestMatchFoldsCaseOnWindows(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("case folding is Windows only")
	}
	rs := roots("prj-a", `C:\Users\X\Tsukuru`)
	if id, ok := Match(rs, `c:/users/x/tsukuru/web`); !ok || id != "prj-a" {
		t.Errorf("got %q, %v", id, ok)
	}
}

func TestCleanRefusesUNCOnWindows(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("UNC paths exist on Windows only")
	}
	for _, p := range []string{`\\server\share\dir`, `\\?\C:\dir`, `\\.\C:\dir`, `\dir`} {
		if _, err := Clean(p); !errors.Is(err, ErrNotAbsolute) {
			t.Errorf("Clean(%q) = %v, want ErrNotAbsolute", p, err)
		}
	}
	if got, err := Clean(`c:/Work/x`); err != nil || got != `c:\Work\x` {
		t.Errorf("drive path: %q, %v", got, err)
	}
}
