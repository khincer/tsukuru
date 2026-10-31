//go:build stubweb

// Package webdist embeds a committed placeholder client so headless tests run
// without a web build. Never use this tag for a shipped binary.
package webdist

import (
	"embed"
	"io/fs"
)

//go:embed all:stub
var embedded embed.FS

// FS returns the placeholder with index.html at its root.
func FS() fs.FS {
	sub, err := fs.Sub(embedded, "stub")
	if err != nil {
		return nil
	}
	return sub
}
