package logfile

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func read(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// The log lives in <local app data>\Tsukuru\logs, as os.UserCacheDir resolves it.
func TestDirIsUnderLocalAppData(t *testing.T) {
	base := t.TempDir()
	t.Setenv("LocalAppData", base)
	t.Setenv("XDG_CACHE_HOME", base) // the same rule off Windows
	got, err := Dir()
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(base, "Tsukuru", "logs"); got != want {
		t.Errorf("Dir = %q, want %q", got, want)
	}
}

// An unset or relative local app data has no safe place to write: no fallback
// to the working directory or anywhere else.
func TestDirRefusesUnsetOrRelativeBase(t *testing.T) {
	for _, v := range []string{"", "relative"} {
		t.Setenv("LocalAppData", v)
		t.Setenv("XDG_CACHE_HOME", v)
		if v == "" {
			t.Setenv("HOME", "")
		}
		if got, err := Dir(); err == nil {
			t.Errorf("LocalAppData=%q: Dir = %q, want an error", v, got)
		}
	}
}

// Open creates the missing directory and the file, and appends across opens.
func TestOpenCreatesDirAndAppends(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "Tsukuru", "logs")
	for _, line := range []string{"one\n", "two\n"} {
		f, err := Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write([]byte(line)); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if got := read(t, filepath.Join(dir, Name)); got != "one\ntwo\n" {
		t.Errorf("log = %q", got)
	}
}

// A path that cannot hold a directory is an error, never a panic.
func TestOpenFailsWhenDirIsAFile(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if f, err := Open(filepath.Join(file, "logs")); err == nil {
		f.Close()
		t.Fatal("Open under a file succeeded")
	}
}

// Past the cap the file rotates: tsukuru.log -> .1 -> .2 ..., keeping `keep` old files.
func TestRotatesAtCapKeepingAFixedNumber(t *testing.T) {
	dir := t.TempDir()
	f, err := open(dir, 10, 2)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range []string{"aaaaaaaa\n", "bbbbbbbb\n", "cccccccc\n", "dddddddd\n"} {
		if _, err := f.Write([]byte(l)); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{Name: "dddddddd\n", Name + ".1": "cccccccc\n", Name + ".2": "bbbbbbbb\n"}
	for n, w := range want {
		if got := read(t, filepath.Join(dir, n)); got != w {
			t.Errorf("%s = %q, want %q", n, got, w)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, Name+".3")); !os.IsNotExist(err) {
		t.Errorf("%s.3 exists (err=%v): only 2 old files are kept", Name, err)
	}
}

// An existing file already past the cap rotates on the first write, not never.
func TestExistingOversizedFileRotatesOnFirstWrite(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, Name), []byte(strings.Repeat("x", 20)), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := open(dir, 10, 1)
	if err != nil {
		t.Fatal(err)
	}
	f.Write([]byte("new\n"))
	f.Close()
	if got := read(t, filepath.Join(dir, Name)); got != "new\n" {
		t.Errorf("log = %q, want only the new line", got)
	}
}

func TestDefaultsAreFiveMiBAndThreeFiles(t *testing.T) {
	if MaxSize != 5<<20 || Keep != 3 || Name != "tsukuru.log" {
		t.Errorf("MaxSize=%d Keep=%d Name=%q", MaxSize, Keep, Name)
	}
}

// A write after Close is dropped quietly: a Node goroutine that logs late must
// not fail or reopen the file.
func TestWriteAfterCloseIsDropped(t *testing.T) {
	dir := t.TempDir()
	f, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	if n, err := f.Write([]byte("late\n")); err != nil || n != 5 {
		t.Errorf("Write after Close = %d, %v", n, err)
	}
	if got := read(t, filepath.Join(dir, Name)); got != "" {
		t.Errorf("log = %q, want empty", got)
	}
	if err := f.Close(); err != nil {
		t.Errorf("second Close = %v", err)
	}
}

// The Node writes from several goroutines; every line lands whole.
func TestConcurrentWritesKeepWholeLines(t *testing.T) {
	dir := t.TempDir()
	f, err := open(dir, 1<<20, 1)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 50 {
				f.Write([]byte("0123456789\n"))
			}
		}()
	}
	wg.Wait()
	f.Close()
	got := read(t, filepath.Join(dir, Name))
	if n := strings.Count(got, "0123456789\n"); n != 400 || len(got) != 400*11 {
		t.Errorf("%d whole lines, %d bytes; want 400 and %d", n, len(got), 400*11)
	}
}
