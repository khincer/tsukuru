package claude

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

// These tests read fixtures from temp directories and start no child, so they
// run on every OS (they are not gated by requireTreeOwnership).

const (
	fxA = "11111111-1111-4111-8111-111111111111"
	fxB = "22222222-2222-4222-8222-222222222222"
	fxC = "33333333-3333-4333-8333-333333333333"

	sidValid      = "44444444-4444-4444-8444-444444444444"
	sidUnknown    = "66666666-6666-4666-8666-666666666666"
	sidNoCwd      = "77777777-7777-4777-8777-777777777777"
	sidUnreadable = "88888888-8888-4888-8888-888888888888"
	sidEmpty      = "55555555-5555-4555-8555-555555555555"
)

var baseTime = time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)

// stageFixture copies testdata/sessions/<name> to dest and returns dest.
func stageFixture(t *testing.T, name, dest string) string {
	t.Helper()
	return stageTestdata(t, "sessions", name, dest)
}

// stageTestdata copies testdata/<family>/<name> to dest and returns dest.
func stageTestdata(t *testing.T, family, name, dest string) string {
	t.Helper()
	src := filepath.Join("testdata", family, name)
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		target := filepath.Join(dest, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(target, b, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
	return dest
}

func touch(t *testing.T, path string, ts time.Time) {
	t.Helper()
	if err := os.Chtimes(path, ts, ts); err != nil {
		t.Fatal(err)
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// openRecorder is the open seam: it records every path opened, counts the bytes
// read and refuses the files named in fail.
type openRecorder struct {
	mu    sync.Mutex
	paths []string
	read  int64
	fail  map[string]bool // file base name -> refuse
}

func (r *openRecorder) open(path string) (sessionFile, error) {
	r.mu.Lock()
	r.paths = append(r.paths, path)
	refuse := r.fail[filepath.Base(path)]
	r.mu.Unlock()
	if refuse {
		return nil, errors.New("open refused")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	return &countingFile{File: f, r: r}, nil
}

type countingFile struct {
	*os.File
	r *openRecorder
}

func (c *countingFile) ReadAt(p []byte, off int64) (int, error) {
	n, err := c.File.ReadAt(p, off)
	c.r.mu.Lock()
	c.r.read += int64(n)
	c.r.mu.Unlock()
	return n, err
}

// scanFor returns a scan rooted at the config dir root, with the recording open seam.
func scanFor(root string) (*sessionScan, *openRecorder) {
	rec := &openRecorder{fail: map[string]bool{}}
	s := newSessionScan(func(k string) string {
		if k == "CLAUDE_CONFIG_DIR" {
			return root
		}
		return ""
	})
	s.open = rec.open
	return s, rec
}

func ids(ss []sessionView) []string {
	out := make([]string, len(ss))
	for i, s := range ss {
		out[i] = s.ID
	}
	return out
}

// sessionView is the comparable part of a listed session.
type sessionView struct{ ID, ProjectID, Directory, Title string }

func list(t *testing.T, s *sessionScan) []sessionView {
	t.Helper()
	got, err := s.list(context.Background())
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	out := make([]sessionView, len(got))
	for i, g := range got {
		out[i] = sessionView{g.ID, g.ProjectID, g.Directory, g.Title}
	}
	return out
}

func jsonLine(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b) + "\n"
}

func userEntry(t *testing.T, sid, cwd string, content any, extra map[string]any) string {
	e := map[string]any{
		"type": "user", "sessionId": sid, "cwd": cwd, "isSidechain": false,
		"timestamp": "2026-01-01T00:00:01.000Z",
		"message":   map[string]any{"role": "user", "content": content},
	}
	for k, v := range extra {
		e[k] = v
	}
	return jsonLine(t, e)
}

func TestSessionsListNewestFirstWithCwdAsDirectory(t *testing.T) {
	root := stageFixture(t, "basic", t.TempDir())
	pa := filepath.Join(root, "projects", "C--Users-placeholder-my-proj", fxA+".jsonl")
	pb := filepath.Join(root, "projects", "-home-placeholder-my-proj", fxB+".jsonl")
	pc := filepath.Join(root, "projects", "C--Users-placeholder-my-proj", fxC+".jsonl")
	touch(t, pa, baseTime)
	touch(t, pb, baseTime.Add(2*time.Hour))
	touch(t, pc, baseTime.Add(time.Hour))

	s, _ := scanFor(root)
	got := list(t, s)
	want := []sessionView{
		// The directory name would decode to /home/placeholder/my/proj: the cwd wins.
		{fxB, "-home-placeholder-my-proj", "/home/placeholder/my-proj", "Placeholder prompt B"},
		// A Windows-style cwd and a part-list user content.
		{fxC, "C--Users-placeholder-my-proj", `C:\Users\placeholder\my-proj\sub`, "Placeholder prompt C"},
		{fxA, "C--Users-placeholder-my-proj", `C:\Users\placeholder\my-proj`, "Placeholder prompt A"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("sessions\n got %+v\nwant %+v", got, want)
	}

	full, _ := s.list(context.Background())
	if full[0].Updated != baseTime.Add(2*time.Hour).UnixMilli() || full[2].Updated != baseTime.UnixMilli() {
		t.Fatalf("Updated must be the file mtime in unix ms, got %d and %d", full[0].Updated, full[2].Updated)
	}
}

func TestSessionsCapped50(t *testing.T) {
	root := t.TempDir()
	const n = 60
	var all []string
	for i := 0; i < n; i++ {
		sid := fmt.Sprintf("%08x-0000-4000-8000-000000000000", i)
		p := filepath.Join(root, "projects", fmt.Sprintf("proj-%d", i%3), sid+".jsonl")
		writeFile(t, p, userEntry(t, sid, "/work/p", "Placeholder prompt", nil))
		touch(t, p, baseTime.Add(time.Duration(i)*time.Minute))
		all = append(all, sid)
	}
	s, _ := scanFor(root)
	got := ids(list(t, s))
	if len(got) != 50 {
		t.Fatalf("got %d sessions, want 50", len(got))
	}
	for i, sid := range got { // newest first across project folders
		if want := all[n-1-i]; sid != want {
			t.Fatalf("position %d = %s, want %s", i, sid, want)
		}
	}
}

func TestSessionsCapCountsOnlyUsableSessions(t *testing.T) {
	root := t.TempDir()
	var usable []string
	for i := 0; i < 52; i++ {
		sid := fmt.Sprintf("%08x-0000-4000-8000-000000000000", i)
		p := filepath.Join(root, "projects", "p", sid+".jsonl")
		content := userEntry(t, sid, "/work/p", "Placeholder prompt", nil)
		if i >= 50 { // the two newest files are empty
			content = ""
		} else {
			usable = append(usable, sid)
		}
		writeFile(t, p, content)
		touch(t, p, baseTime.Add(time.Duration(i)*time.Minute))
	}
	s, _ := scanFor(root)
	got := ids(list(t, s))
	if len(got) != 50 || got[0] != usable[49] || got[49] != usable[0] {
		t.Fatalf("got %d sessions %v..., want the 50 usable ones newest first", len(got), got[:1])
	}
}

func TestSessionsTitleFromSummaryEntryWhenPresent(t *testing.T) {
	root := t.TempDir()
	filler := strings.Repeat(jsonLine(t, map[string]any{"type": "attachment", "pad": strings.Repeat("x", 1000)}), 200)
	if len(filler) < 2*sessionReadWindow {
		t.Fatal("filler too small to push the summary past the head window")
	}
	cases := []struct {
		sid, title, content string
	}{
		{ // the summary sits only in the tail, far beyond the head window
			"a0000000-0000-4000-8000-000000000001", "Placeholder tail summary",
			userEntry(t, "a0000000-0000-4000-8000-000000000001", "/work/p", "Placeholder first prompt", nil) +
				filler + jsonLine(t, map[string]any{"type": "summary", "summary": "Placeholder tail summary", "leafUuid": "x"}),
		},
		{ // two summaries: the newest wins
			"a0000000-0000-4000-8000-000000000002", "Placeholder newer summary",
			userEntry(t, "a0000000-0000-4000-8000-000000000002", "/work/p", "Placeholder first prompt", nil) +
				jsonLine(t, map[string]any{"type": "summary", "summary": "Placeholder older summary"}) +
				jsonLine(t, map[string]any{"type": "summary", "summary": "Placeholder newer summary"}),
		},
		{ // no summary entry exists in current transcripts: the first user text is the title
			"a0000000-0000-4000-8000-000000000003", "Placeholder first prompt",
			userEntry(t, "a0000000-0000-4000-8000-000000000003", "/work/p", "Placeholder first prompt", nil) + filler,
		},
	}
	for _, c := range cases {
		writeFile(t, filepath.Join(root, "projects", "p", c.sid+".jsonl"), c.content)
	}
	s, _ := scanFor(root)
	got := map[string]string{}
	for _, v := range list(t, s) {
		got[v.ID] = v.Title
	}
	for _, c := range cases {
		if got[c.sid] != c.title {
			t.Errorf("session %s title = %q, want %q", c.sid, got[c.sid], c.title)
		}
	}
}

// Current Claude Code writes no summary line: a name the user chose is a custom-title line and
// a generated one is an ai-title line. The user's name wins over the generated one, the newest
// of each kind wins, and both win over a summary and over the first prompt.
func TestSessionsTitleFromCustomAndAITitle(t *testing.T) {
	root := t.TempDir()
	filler := strings.Repeat(jsonLine(t, map[string]any{"type": "attachment", "pad": strings.Repeat("x", 1000)}), 200)
	title := func(kind, key, sid, v string) string {
		return jsonLine(t, map[string]any{"type": kind, key: v, "sessionId": sid})
	}
	cases := []struct {
		sid, want, content string
	}{
		{"b0000000-0000-4000-8000-000000000001", "Placeholder generated name",
			userEntry(t, "b0000000-0000-4000-8000-000000000001", "/w", "Placeholder first prompt", nil) +
				filler + title("ai-title", "aiTitle", "b0000000-0000-4000-8000-000000000001", "Placeholder generated name")},
		{"b0000000-0000-4000-8000-000000000002", "Placeholder chosen name",
			userEntry(t, "b0000000-0000-4000-8000-000000000002", "/w", "Placeholder first prompt", nil) +
				title("custom-title", "customTitle", "b0000000-0000-4000-8000-000000000002", "Placeholder chosen name") +
				title("ai-title", "aiTitle", "b0000000-0000-4000-8000-000000000002", "Placeholder generated name") +
				jsonLine(t, map[string]any{"type": "summary", "summary": "Placeholder summary"})},
		{"b0000000-0000-4000-8000-000000000003", "Placeholder newer generated name",
			userEntry(t, "b0000000-0000-4000-8000-000000000003", "/w", "Placeholder first prompt", nil) +
				title("ai-title", "aiTitle", "b0000000-0000-4000-8000-000000000003", "Placeholder older generated name") +
				title("ai-title", "aiTitle", "b0000000-0000-4000-8000-000000000003", "Placeholder newer generated name")},
		{"b0000000-0000-4000-8000-000000000004", "Placeholder first prompt",
			userEntry(t, "b0000000-0000-4000-8000-000000000004", "/w", "Placeholder first prompt", nil) +
				title("ai-title", "aiTitle", "b0000000-0000-4000-8000-000000000099", "Placeholder other session")},
	}
	for _, c := range cases {
		writeFile(t, filepath.Join(root, "projects", "p", c.sid+".jsonl"), c.content)
	}
	s, _ := scanFor(root)
	got := map[string]string{}
	for _, v := range list(t, s) {
		got[v.ID] = v.Title
	}
	for _, c := range cases {
		if got[c.sid] != c.want {
			t.Errorf("session %s title = %q, want %q", c.sid, got[c.sid], c.want)
		}
	}
}

// A slash command or a shell escape is stored as a user message wrapped in tags. It is never
// shown raw: a later real prompt is the title, and with none the command itself is.
func TestSessionsTitleSkipsCommandWrappers(t *testing.T) {
	clear := "<command-name>/clear</command-name>\n<command-message>clear</command-message>\n<command-args></command-args>"
	stdout := "<local-command-stdout></local-command-stdout>"
	cases := []struct {
		name, content, want string
	}{
		{"a prompt after a command is the title",
			userEntry(t, fxA, "/w", clear, nil) + userEntry(t, fxA, "/w", stdout, nil) +
				userEntry(t, fxA, "/w", "Placeholder real prompt", nil),
			"Placeholder real prompt"},
		{"only a command: the command and its arguments",
			userEntry(t, fxA, "/w", "<command-name>/review</command-name>\n<command-message>review</command-message>\n<command-args>Placeholder args</command-args>", nil),
			"/review Placeholder args"},
		{"a shell escape is shown as the command it ran",
			userEntry(t, fxA, "/w", "<bash-input>Placeholder cmd</bash-input>", nil) +
				userEntry(t, fxA, "/w", "<bash-stdout>Placeholder out</bash-stdout><bash-stderr></bash-stderr>", nil),
			"! Placeholder cmd"},
		{"command output alone leaves the title empty",
			userEntry(t, fxA, "/w", stdout, nil),
			""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			writeFile(t, filepath.Join(root, "projects", "p", fxA+".jsonl"), c.content)
			s, _ := scanFor(root)
			got := list(t, s)
			if len(got) != 1 || got[0].Title != c.want {
				t.Fatalf("sessions = %+v, want one with title %q", got, c.want)
			}
		})
	}
}

func TestSessionsReadsAtMostHeadAndTailWindows(t *testing.T) {
	root := t.TempDir()
	big := strings.Repeat(jsonLine(t, map[string]any{"type": "attachment", "pad": strings.Repeat("x", 1000)}), 1100)
	content := userEntry(t, fxA, "/work/p", "Placeholder prompt", nil) + big +
		jsonLine(t, map[string]any{"type": "summary", "summary": "Placeholder tail summary"})
	if len(content) < 1<<20 {
		t.Fatalf("fixture is only %d bytes, want at least 1 MiB", len(content))
	}
	writeFile(t, filepath.Join(root, "projects", "p", fxA+".jsonl"), content)
	s, rec := scanFor(root)
	got := list(t, s)
	if len(got) != 1 || got[0].Title != "Placeholder tail summary" {
		t.Fatalf("sessions = %+v", got)
	}
	if rec.read > 2*sessionReadWindow {
		t.Fatalf("read %d bytes of a %d byte file, want at most %d (head + tail)", rec.read, len(content), 2*sessionReadWindow)
	}
}

func TestSessionsTitleFallbackFirstUserText(t *testing.T) {
	long := strings.Repeat("é", 100) // multi-byte: the cut must fall on a rune boundary
	cases := []struct {
		name, content, want string
	}{
		{"skips meta and sidechain entries",
			userEntry(t, fxA, "/w", "Placeholder caveat", map[string]any{"isMeta": true}) +
				userEntry(t, fxA, "/w", "Placeholder subagent", map[string]any{"isSidechain": true}) +
				userEntry(t, fxA, "/w", "Placeholder real prompt", nil),
			"Placeholder real prompt"},
		{"takes the first text part of a part list",
			userEntry(t, fxA, "/w", []any{
				map[string]any{"type": "tool_result", "tool_use_id": "t1", "content": "Placeholder output"},
				map[string]any{"type": "text", "text": "Placeholder part text"},
			}, nil),
			"Placeholder part text"},
		{"one line, whitespace collapsed",
			userEntry(t, fxA, "/w", "Placeholder\n  multi\tline\r\n prompt", nil),
			"Placeholder multi line prompt"},
		{"80 runes at most",
			userEntry(t, fxA, "/w", long, nil),
			strings.Repeat("é", 80)},
		{"no user text leaves the title empty",
			jsonLine(t, map[string]any{"type": "assistant", "sessionId": fxA, "cwd": "/w",
				"message": map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "text", "text": "Placeholder answer"}}}}),
			""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			writeFile(t, filepath.Join(root, "projects", "p", fxA+".jsonl"), c.content)
			s, _ := scanFor(root)
			got := list(t, s)
			if len(got) != 1 || got[0].Title != c.want {
				t.Fatalf("sessions = %+v, want one with title %q", got, c.want)
			}
			if !utf8.ValidString(got[0].Title) {
				t.Fatal("title is not valid UTF-8")
			}
		})
	}
}

func TestSessionsSkipsEmptyUnreadableUnknownNoCwdNonUUID(t *testing.T) {
	setup := func(t *testing.T) string {
		root := stageFixture(t, "skips", t.TempDir())
		writeFile(t, filepath.Join(root, "projects", "p1", sidEmpty+".jsonl"), "")
		touch(t, filepath.Join(root, "projects", "p1", sidValid+".jsonl"), time.Now().Add(time.Hour)) // newer than the freshly staged files
		return root
	}

	t.Run("bad files are skipped without an error", func(t *testing.T) {
		s, rec := scanFor(setup(t))
		rec.fail[sidUnreadable+".jsonl"] = true
		got := list(t, s)
		want := []sessionView{{sidValid, "p1", "/work/valid", "Placeholder valid prompt"}}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("got %+v, want %+v", got, want)
		}
	})
	t.Run("an unreadable file is the only reason it is missing", func(t *testing.T) {
		s, _ := scanFor(setup(t))
		got := ids(list(t, s))
		if want := []string{sidValid, sidUnreadable}; !reflect.DeepEqual(got, want) {
			t.Fatalf("got %v, want %v (empty, unknown, no-cwd and non-UUID files still skipped)", got, want)
		}
	})
}

func TestSessionsMissingProjectsDirEmpty(t *testing.T) {
	t.Run("config dir without projects", func(t *testing.T) {
		root := t.TempDir()
		writeFile(t, filepath.Join(root, "settings.json"), "{}")
		s, _ := scanFor(root)
		got, err := s.list(context.Background())
		if err != nil || got == nil || len(got) != 0 {
			t.Fatalf("got %#v, %v; want an empty non-nil list and no error", got, err)
		}
	})
	t.Run("config dir itself missing", func(t *testing.T) {
		s, _ := scanFor(filepath.Join(t.TempDir(), "absent"))
		got, err := s.list(context.Background())
		if err != nil || got == nil || len(got) != 0 {
			t.Fatalf("got %#v, %v; want an empty non-nil list and no error", got, err)
		}
	})
	t.Run("projects with transcripts is not empty", func(t *testing.T) {
		s, _ := scanFor(stageFixture(t, "basic", t.TempDir()))
		if got := list(t, s); len(got) != 3 {
			t.Fatalf("got %d sessions, want 3", len(got))
		}
	})
}

func TestSessionsHonorsClaudeConfigDir(t *testing.T) {
	env := stageFixture(t, "basic", t.TempDir())
	home := t.TempDir()
	stageFixture(t, "skips", filepath.Join(home, ".claude"))

	a := New(Config{})
	rec := &openRecorder{fail: map[string]bool{}}
	a.scan.open = rec.open
	a.scan.home = func() (string, error) { return home, nil }

	a.scan.getenv = func(k string) string {
		if k == "CLAUDE_CONFIG_DIR" {
			return env
		}
		return ""
	}
	got, err := a.Sessions(context.Background())
	if err != nil || len(got) != 3 {
		t.Fatalf("with CLAUDE_CONFIG_DIR: %d sessions, %v; want the 3 of the env dir", len(got), err)
	}
	for _, p := range rec.paths {
		if !strings.HasPrefix(p, env) {
			t.Fatalf("opened %q outside CLAUDE_CONFIG_DIR", p)
		}
	}

	a.scan.getenv = func(string) string { return "" }
	rec.paths = nil
	got, err = a.Sessions(context.Background())
	if err != nil || len(got) == 0 {
		t.Fatalf("without CLAUDE_CONFIG_DIR: %d sessions, %v; want the ones under ~/.claude", len(got), err)
	}
	for _, g := range got {
		if g.ID == fxA || g.ID == fxB || g.ID == fxC {
			t.Fatalf("session %s came from the env dir, not ~/.claude", g.ID)
		}
	}
	for _, p := range rec.paths {
		if !strings.HasPrefix(p, filepath.Join(home, ".claude")) {
			t.Fatalf("opened %q outside ~/.claude", p)
		}
	}
}

func TestOnlyProjectsJsonlOpened(t *testing.T) {
	root := stageFixture(t, "skips", t.TempDir())
	s, rec := scanFor(root)
	list(t, s)

	if len(rec.paths) == 0 {
		t.Fatal("nothing was opened: the test proves nothing")
	}
	opened := map[string]bool{}
	for _, p := range rec.paths {
		rel, err := filepath.Rel(root, p)
		if err != nil {
			t.Fatal(err)
		}
		parts := strings.Split(rel, string(filepath.Separator))
		if len(parts) != 3 || parts[0] != "projects" || !uuidRe.MatchString(strings.TrimSuffix(parts[2], ".jsonl")) || !strings.HasSuffix(parts[2], ".jsonl") {
			t.Fatalf("opened %q, which is not projects/*/<uuid>.jsonl", rel)
		}
		opened[parts[2]] = true
	}
	want := map[string]bool{
		sidValid + ".jsonl": true, sidUnknown + ".jsonl": true,
		sidNoCwd + ".jsonl": true, sidUnreadable + ".jsonl": true,
	}
	if !reflect.DeepEqual(opened, want) {
		t.Fatalf("opened %v, want %v", opened, want)
	}
}

func TestSessionsIgnoresProjectSubdirectories(t *testing.T) {
	root := stageFixture(t, "subdirs", t.TempDir())
	s, rec := scanFor(root)
	got := list(t, s)
	want := []sessionView{{"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", "p1", "/work/top", "Placeholder top level prompt"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	for _, p := range rec.paths {
		if strings.Contains(p, "subagents") || strings.Contains(p, "bbbbbbbb") || strings.Contains(p, "cccccccc") {
			t.Fatalf("opened %q below a project subdirectory", p)
		}
	}
}

func TestSessionsRemembersCwdPerSession(t *testing.T) {
	s, _ := scanFor(stageFixture(t, "basic", t.TempDir()))
	if _, ok := s.cwdOf(fxA); ok {
		t.Fatal("the cache knows a session before any scan")
	}
	list(t, s)
	if dir, ok := s.cwdOf(fxA); !ok || dir != `C:\Users\placeholder\my-proj` {
		t.Fatalf("cwdOf(A) = %q, %v", dir, ok)
	}
	if dir, ok := s.cwdOf(fxB); !ok || dir != "/home/placeholder/my-proj" {
		t.Fatalf("cwdOf(B) = %q, %v", dir, ok)
	}
	if _, ok := s.cwdOf("99999999-9999-4999-8999-999999999999"); ok {
		t.Fatal("the cache knows a session that was never listed")
	}
}
