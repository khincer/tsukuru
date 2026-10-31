//go:build !stubweb

// Package webdist embeds the built web client. The dist directory is a
// gitignored copy of web/dist made by build.ps1; a checkout without it does
// not compile, so a forgotten copy can never ship an empty client.
package webdist

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var embedded embed.FS

// FS returns the client with index.html at its root.
func FS() fs.FS {
	sub, err := fs.Sub(embedded, "dist")
	if err != nil {
		return nil
	}
	return sub
}
