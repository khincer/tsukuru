package webdist

import (
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func hasRegularIndex(t *testing.T) {
	t.Helper()
	fsys := FS()
	if fsys == nil {
		t.Fatal("FS() is nil")
	}
	info, err := fs.Stat(fsys, "index.html")
	if err != nil {
		t.Fatalf("index.html missing from the embedded client: %v", err)
	}
	if !info.Mode().IsRegular() || info.Size() == 0 {
		t.Fatalf("index.html is not a non-empty regular file: %v", info.Mode())
	}
}

// DS-1.S5: the embedded client (the real dist, or the stub under -tags stubweb)
// carries a usable index.html at its root.
func TestEmbeddedClientHasIndexHTML(t *testing.T) { hasRegularIndex(t) }

// DS-6.S3: a checkout without the copied dist and without the stub tag must
// fail to build, with an embed error, instead of shipping an empty client.
func TestBuildWithoutDistFailsClearly(t *testing.T) {
	src, err := os.ReadFile("webdist.go")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module scratch\n\ngo 1.27.3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "webdist.go"), src, 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("go", "build", "./...")
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("build without dist succeeded:\n%s", out)
	}
	if !strings.Contains(string(out), "no matching files") {
		t.Errorf("failure is not the embed pattern error:\n%s", out)
	}
}
