package claude

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"tsukuru/node/internal/provider"
)

// These tests start no real child (fake sessions, or a spawn refused before the
// start), so they run on every OS.

// putTranscript writes a one-line transcript <root>/projects/<project>/<sid>.jsonl
// whose entry records cwd (none when cwd is empty) and returns its path.
func putTranscript(t *testing.T, root, project, sid, cwd string) string {
	t.Helper()
	e := map[string]any{"type": "user", "sessionId": sid, "message": map[string]any{"role": "user", "content": "hi"}}
	if cwd != "" {
		e["cwd"] = cwd
	}
	line, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(root, "projects", project, sid+".jsonl")
	writeFile(t, p, string(line)+"\n")
	return p
}

// useScan points the rig's SendPrompt at an on-disk scan over root.
func useScan(r *rig, root string) (*sessionScan, *openRecorder) {
	s, rec := scanFor(root)
	r.a.scan = s
	r.a.locate = s.locate
	return s, rec
}

func TestLocateUsesScanForSendPrompt(t *testing.T) {
	root := t.TempDir()
	putTranscript(t, root, "proj-a", s1, `C:\work\recorded-dir`)
	r := newRig(t)
	useScan(r, root)

	r.prompt(s1, "go")
	r.mu.Lock()
	spawns := append([]spawnConfig(nil), r.spawns...)
	r.mu.Unlock()
	if len(spawns) != 1 || spawns[0].Dir != `C:\work\recorded-dir` || spawns[0].SessionID != s1 {
		t.Fatalf("spawns = %+v, want one child for %s in the transcript's cwd", spawns, s1)
	}

	// An id no transcript holds spawns nothing.
	if err := r.a.SendPrompt(r.ctx, s2, "x"); !errors.Is(err, provider.ErrSessionNotFound) || r.spawned() != 1 {
		t.Fatalf("unknown id: err = %v, spawned %d; want ErrSessionNotFound and no new spawn", err, r.spawned())
	}
}

func TestNewAdapterLocatesThroughItsScan(t *testing.T) {
	root := t.TempDir()
	putTranscript(t, root, "p", s1, `C:\w`)
	a := New(Config{})
	a.scan, _ = scanFor(root)
	if dir, err := a.locate(context.Background(), s1); err != nil || dir != `C:\w` {
		t.Fatalf("default locate = %q, %v; want the transcript's cwd", dir, err)
	}
	if _, err := a.locate(context.Background(), s2); !errors.Is(err, provider.ErrSessionNotFound) {
		t.Fatalf("default locate of an unknown id = %v, want ErrSessionNotFound", err)
	}
}

func TestLocateCacheHitDoesNotTouchDisk(t *testing.T) {
	root := t.TempDir()
	putTranscript(t, root, "p", fxA, `C:\a`)
	s, rec := scanFor(root)
	list(t, s)
	rec.mu.Lock()
	rec.paths = nil
	rec.mu.Unlock()

	dir, err := s.locate(context.Background(), fxA)
	if err != nil || dir != `C:\a` {
		t.Fatalf("locate = %q, %v", dir, err)
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if len(rec.paths) != 0 {
		t.Fatalf("a listed session was looked up on disk again: %v", rec.paths)
	}
}

func TestLocateMissReadsOnlyThatTranscript(t *testing.T) {
	root := t.TempDir()
	putTranscript(t, root, "p1", fxA, `C:\a`)
	want := putTranscript(t, root, "p2", fxB, `C:\b`)
	putTranscript(t, root, "p3", fxC, `C:\c`)
	s, rec := scanFor(root)

	for i := 0; i < 2; i++ { // the second call is served by the cache
		dir, err := s.locate(context.Background(), fxB)
		if err != nil || dir != `C:\b` {
			t.Fatalf("locate = %q, %v", dir, err)
		}
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if !reflect.DeepEqual(rec.paths, []string{want}) {
		t.Fatalf("opened %v, want only %v once", rec.paths, want)
	}
	if dir, ok := s.cwdOf(fxB); !ok || dir != `C:\b` {
		t.Fatalf("cwdOf = %q, %v; the lookup was not remembered", dir, ok)
	}
}

func TestLocateNeverBuildsAPathFromAnUnvalidatedID(t *testing.T) {
	root := t.TempDir()
	putTranscript(t, root, "p", fxA, `C:\a`)
	writeFile(t, filepath.Join(root, "outside.jsonl"), `{"type":"user","cwd":"C:\\outside"}`+"\n")
	s, rec := scanFor(root)

	for _, sid := range []string{"", "*", "?", "../../outside", `..\..\outside`, "p/" + fxA, fxA + "/", fxA + ".jsonl", "not-a-uuid"} {
		if dir, err := s.locate(context.Background(), sid); !errors.Is(err, provider.ErrSessionNotFound) || dir != "" {
			t.Errorf("locate(%q) = %q, %v; want ErrSessionNotFound", sid, dir, err)
		}
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if len(rec.paths) != 0 {
		t.Fatalf("a malformed id reached the disk: %v", rec.paths)
	}
}

func TestLocateUnusableTranscriptIsNotFound(t *testing.T) {
	root := t.TempDir()
	putTranscript(t, root, "p", sidNoCwd, "")
	putTranscript(t, root, "p", sidUnreadable, `C:\u`)
	if err := os.MkdirAll(filepath.Join(root, "projects", "p", fxA+".jsonl"), 0o755); err != nil { // a directory, not a transcript
		t.Fatal(err)
	}
	s, rec := scanFor(root)
	rec.fail[sidUnreadable+".jsonl"] = true

	for name, sid := range map[string]string{"no cwd": sidNoCwd, "unreadable": sidUnreadable, "directory": fxA, "absent": sidUnknown} {
		if dir, err := s.locate(context.Background(), sid); !errors.Is(err, provider.ErrSessionNotFound) || dir != "" {
			t.Errorf("%s: locate = %q, %v; want ErrSessionNotFound", name, dir, err)
		}
	}
	if _, ok := s.cwdOf(sidNoCwd); ok {
		t.Error("a session without a cwd was remembered")
	}
}

func TestSendPromptWhoseDirectoryIsGoneFailsWithTheFixedError(t *testing.T) {
	root := t.TempDir()
	gone := filepath.Join(t.TempDir(), "removed")
	putTranscript(t, root, "p", s1, gone)
	r := newRig(t)
	useScan(r, root)
	r.a.newSession = newStdio // refuses before it starts anything: the directory is checked first

	err := r.a.SendPrompt(r.ctx, s1, "x")
	if err == nil || err.Error() != "session directory is gone" || strings.Contains(err.Error(), gone) {
		t.Fatalf("err = %v, want the fixed directory-gone text", err)
	}
	if r.procCount() != 0 || r.spawned() != 0 {
		t.Fatalf("a child was tracked or spawned: procs %d, spawns %d", r.procCount(), r.spawned())
	}
}

// gatedOpen makes the open seam of s wait for release() on the files of the
// sessions named in slow, announcing each arrival on entered. release is also
// run at cleanup, so a failed test never leaves a lookup stuck.
func gatedOpen(t *testing.T, s *sessionScan, rec *openRecorder, slow ...string) (entered chan string, release func()) {
	gate, once := make(chan struct{}), sync.Once{}
	release = func() { once.Do(func() { close(gate) }) }
	t.Cleanup(release)
	entered = make(chan string, 8)
	s.open = func(path string) (sessionFile, error) {
		for _, sid := range slow {
			if strings.HasSuffix(path, sid+".jsonl") {
				entered <- sid
				<-gate
			}
		}
		return rec.open(path)
	}
	return entered, release
}

func waitEntered(t *testing.T, entered chan string, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		select {
		case <-entered:
		case <-time.After(guard):
			t.Fatalf("only %d of %d lookups reached the disk: a lookup blocks the others", i, n)
		}
	}
}

func TestSlowLookupDoesNotBlockOtherSessions(t *testing.T) {
	root := t.TempDir()
	putTranscript(t, root, "p", s1, `C:\one`)
	putTranscript(t, root, "p", s2, `C:\two`)
	r := newRig(t)
	s, rec := useScan(r, root)
	entered, release := gatedOpen(t, s, rec, s1)

	slow := r.promptAsync(s1, "slow")
	waitEntered(t, entered, 1) // s1's lookup is now stuck on the disk

	// Another session is prompted and the status read meanwhile.
	meanwhile := make(chan error, 2)
	go func() { meanwhile <- r.a.SendPrompt(r.ctx, s2, "fast") }()
	go func() { _, err := r.a.SessionStatusMap(r.ctx); meanwhile <- err }()
	for i := 0; i < 2; i++ {
		select {
		case err := <-meanwhile:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(guard):
			t.Fatal("a slow lookup of one session blocks SendPrompt or the status of another")
		}
	}
	if got := r.fake(s2).texts(); !reflect.DeepEqual(got, []string{"fast"}) || r.fake(s1) != nil {
		t.Fatalf("s2 stdin %q, s1 child %v", got, r.fake(s1))
	}

	release()
	if err := <-slow; err != nil {
		t.Fatalf("slow SendPrompt: %v", err)
	}
	if got := r.fake(s1).texts(); !reflect.DeepEqual(got, []string{"slow"}) {
		t.Fatalf("s1 stdin %q", got)
	}
}

func TestConcurrentLookupsOfOneSessionSpawnOneChild(t *testing.T) {
	root := t.TempDir()
	putTranscript(t, root, "p", s1, `C:\one`)
	r := newRig(t)
	s, rec := useScan(r, root)
	entered, release := gatedOpen(t, s, rec, s1)

	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = r.a.SendPrompt(r.ctx, s1, "p")
		}()
	}
	waitEntered(t, entered, 2) // both are past the check for a child, inside the lookup
	release()
	wg.Wait()

	if errs[0] != nil || errs[1] != nil {
		t.Fatalf("errors: %v", errs)
	}
	if got := r.fake(s1).texts(); r.spawned() != 1 || len(got) != 2 {
		t.Fatalf("spawned %d, stdin %q; want one child with both prompts", r.spawned(), got)
	}
}
