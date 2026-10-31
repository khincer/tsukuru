//go:build stubweb

package webdist

import (
	"io/fs"
	"strings"
	"testing"
)

// The stub tag serves the committed placeholder, never a real client.
func TestStubWebServesThePlaceholder(t *testing.T) {
	b, err := fs.ReadFile(FS(), "index.html")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "stub") {
		t.Errorf("index.html is not the stub placeholder: %q", b)
	}
}
