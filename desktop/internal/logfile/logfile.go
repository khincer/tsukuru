// Package logfile is the desktop app's log sink: the Node's log, kept in a
// size-capped file under the user's local app data. It holds only what the
// Node writes to its Stderr, which the shell keeps quiet (no pairing code).
package logfile

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"sync"
)

const (
	// Name is the live log file; rotated copies are Name.1 (newest) to Name.Keep.
	Name = "tsukuru.log"
	// MaxSize is the cap past which the live file rotates. One write may pass it.
	MaxSize = 5 << 20
	// Keep is how many rotated files are kept; older ones are removed.
	Keep = 3
)

// Dir is <local app data>\Tsukuru\logs. os.UserCacheDir is %LocalAppData% on
// Windows; an unset or relative value is an error, never the working directory.
func Dir() (string, error) {
	base, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(base) {
		return "", errors.New("logfile: local app data is not an absolute path")
	}
	return filepath.Join(base, "Tsukuru", "logs"), nil
}

// OpenDefault opens the log in Dir.
func OpenDefault() (io.WriteCloser, error) {
	dir, err := Dir()
	if err != nil {
		return nil, err
	}
	return Open(dir)
}

// File is a rotating log file, safe for concurrent writes.
type File struct {
	mu   sync.Mutex
	dir  string
	f    *os.File // nil once closed or after a failed reopen: writes are dropped
	size int64
	max  int64
	keep int
}

// Open opens dir\Name for appending with the default cap, creating dir if it is
// missing. Both are created user-only (0700/0600); on Windows the ACL that
// %LocalAppData% passes down is what keeps them private.
func Open(dir string) (*File, error) { return open(dir, MaxSize, Keep) }

func open(dir string, max int64, keep int) (*File, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	l := &File{dir: dir, max: max, keep: keep}
	f, err := l.openLive(os.O_APPEND)
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	l.f, l.size = f, st.Size()
	return l, nil
}

func (l *File) path(i int) string {
	if i == 0 {
		return filepath.Join(l.dir, Name)
	}
	return filepath.Join(l.dir, Name+"."+strconv.Itoa(i))
}

func (l *File) openLive(flag int) (*os.File, error) {
	return os.OpenFile(l.path(0), os.O_WRONLY|os.O_CREATE|flag, 0o600)
}

// Write appends p, rotating first when p would take a non-empty file past the
// cap. A log sink must never fail the Node: when the file is closed or cannot
// be reopened, p is dropped and reported as written.
func (l *File) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f != nil && l.size > 0 && l.size+int64(len(p)) > l.max {
		l.rotate()
	}
	if l.f == nil {
		return len(p), nil
	}
	n, err := l.f.Write(p)
	l.size += int64(n)
	return n, err
}

// rotate shifts Name.i to Name.i+1, dropping the oldest, moves the live file to
// Name.1 and starts an empty one. The file is closed first: Windows cannot
// rename an open file.
func (l *File) rotate() {
	l.f.Close()
	l.f = nil
	flag := os.O_APPEND
	if l.keep > 0 {
		os.Remove(l.path(l.keep))
		for i := l.keep - 1; i >= 1; i-- {
			os.Rename(l.path(i), l.path(i+1))
		}
		if os.Rename(l.path(0), l.path(1)) != nil {
			flag = os.O_TRUNC // could not move it aside: start over rather than grow
		}
	} else {
		flag = os.O_TRUNC
	}
	f, err := l.openLive(flag)
	if err != nil {
		return
	}
	l.f, l.size = f, 0
}

// Close closes the file. Later writes are dropped; a second Close is a no-op.
func (l *File) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f == nil {
		return nil
	}
	err := l.f.Close()
	l.f = nil
	return err
}
