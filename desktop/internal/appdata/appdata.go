// Package appdata is the desktop app's small local state: <local app data>\Tsukuru.
// It holds marker files only, never an id, a code, a token or a path.
package appdata

import (
	"errors"
	"os"
	"path/filepath"
)

// MarkerContent is what every marker file holds: a constant, so a marker can
// never carry anything identifying.
const MarkerContent = "1\n"

// Dir is <local app data>\Tsukuru. os.UserCacheDir is %LocalAppData% on
// Windows; an unset or relative value is an error, never the working directory.
func Dir() (string, error) {
	base, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(base) {
		return "", errors.New("appdata: local app data is not an absolute path")
	}
	return filepath.Join(base, "Tsukuru"), nil
}

// Marker is a named "this already happened" flag kept as a file in Dir.
type Marker struct {
	// Path is the marker file, directly under Dir.
	Path string
}

// NewMarker returns the marker called name, or an error when Dir has no safe
// base. It touches nothing on disk.
func NewMarker(name string) (*Marker, error) {
	dir, err := Dir()
	if err != nil {
		return nil, err
	}
	return &Marker{Path: filepath.Join(dir, name)}, nil
}

// Seen reports whether the marker file exists.
func (m *Marker) Seen() bool {
	_, err := os.Stat(m.Path)
	return err == nil
}

// Mark creates the folder (0700) and the file (0600) holding MarkerContent.
func (m *Marker) Mark() error {
	if err := os.MkdirAll(filepath.Dir(m.Path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(m.Path, []byte(MarkerContent), 0o600)
}
