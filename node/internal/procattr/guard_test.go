package procattr

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Every child the Node starts must go through NoWindow, or the desktop app flashes a console
// window for it. A file that starts a process must call NoWindow itself, unless it is listed
// here with the place that does it for it.
var startsElsewhere = map[string]string{
	"internal/provider/claude/session.go":       "startProc applies it in proc_windows.go",
	"internal/provider/claude/ccstub/ccstub.go": "test stub, never run by the app",
}

func TestEveryChildProcessHidesItsWindow(t *testing.T) {
	root := filepath.Join("..", "..")
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		src := string(b)
		if !strings.Contains(src, "exec.Command(") && !strings.Contains(src, "exec.CommandContext(") {
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		if _, ok := startsElsewhere[rel]; ok {
			return nil
		}
		if !strings.Contains(src, "procattr.NoWindow(") {
			t.Errorf("%s starts a process without procattr.NoWindow", rel)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
