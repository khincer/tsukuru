package appdata

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func setBase(t *testing.T, v string) {
	t.Helper()
	t.Setenv("LocalAppData", v)
	t.Setenv("XDG_CACHE_HOME", v) // the same rule off Windows
}

// DT-5.S5: the app data folder is <local app data>\Tsukuru.
func TestDirIsUnderLocalAppData(t *testing.T) {
	base := t.TempDir()
	setBase(t, base)
	got, err := Dir()
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(base, "Tsukuru"); got != want {
		t.Errorf("Dir = %q, want %q", got, want)
	}
}

// An unset or relative base has no safe place to write: no fallback.
func TestDirRefusesUnsetOrRelativeBase(t *testing.T) {
	for _, v := range []string{"", "relative"} {
		setBase(t, v)
		if v == "" {
			t.Setenv("HOME", "")
		}
		if dir, err := Dir(); err == nil {
			t.Errorf("base %q: Dir = %q, want an error", v, dir)
		}
		if _, err := NewMarker("x"); err == nil {
			t.Errorf("base %q: NewMarker must fail", v)
		}
	}
}

// DT-5.S1/S3: Mark creates the folder and file; Seen then reports it, also for
// a new marker value (a later run).
func TestMarkerMarkThenSeen(t *testing.T) {
	setBase(t, t.TempDir())
	m, err := NewMarker("first-hide")
	if err != nil {
		t.Fatal(err)
	}
	if m.Seen() {
		t.Fatal("a fresh profile must not have seen the notice")
	}
	if err := m.Mark(); err != nil {
		t.Fatal(err)
	}
	if !m.Seen() {
		t.Error("Seen must be true after Mark")
	}
	again, _ := NewMarker("first-hide")
	if !again.Seen() {
		t.Error("a later run must see the marker")
	}
	other, _ := NewMarker("other")
	if other.Seen() {
		t.Error("markers are per name")
	}
}

// DT-5.S5: the content is a constant and the path is under the Tsukuru folder.
func TestMarkerContentIsConstantAndPathUnderDir(t *testing.T) {
	base := t.TempDir()
	setBase(t, base)
	m, _ := NewMarker("first-hide")
	if err := m.Mark(); err != nil {
		t.Fatal(err)
	}
	dir, _ := Dir()
	if filepath.Dir(m.Path) != dir {
		t.Errorf("marker %q is not directly under %q", m.Path, dir)
	}
	b, err := os.ReadFile(m.Path)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != MarkerContent {
		t.Errorf("content = %q, want the constant %q", b, MarkerContent)
	}
	if runtime.GOOS != "windows" {
		st, _ := os.Stat(m.Path)
		if st.Mode().Perm() != 0o600 {
			t.Errorf("file mode = %v, want 0600", st.Mode().Perm())
		}
		sd, _ := os.Stat(dir)
		if sd.Mode().Perm() != 0o700 {
			t.Errorf("dir mode = %v, want 0700", sd.Mode().Perm())
		}
	}
}

// DT-5.S4: a marker that cannot be written reports it and never claims Seen.
func TestMarkFailsWhenFolderIsBlocked(t *testing.T) {
	base := t.TempDir()
	setBase(t, base)
	// A file where the folder should be makes MkdirAll fail on every OS.
	if err := os.WriteFile(filepath.Join(base, "Tsukuru"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	m, err := NewMarker("first-hide")
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Mark(); err == nil {
		t.Error("Mark must fail")
	}
	if m.Seen() {
		t.Error("Seen must be false when nothing was written")
	}
}
