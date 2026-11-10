package claude

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"tsukuru/node/internal/provider"
)

// The Sessions scan reads Claude Code's transcripts, read-only:
// <config>/projects/<project>/<session-id>.jsonl, where config is
// CLAUDE_CONFIG_DIR or ~/.claude. Nothing else under the config dir is ever
// opened (credentials and settings live there). The project folder name is the
// cwd with every non-alphanumeric character replaced by "-": that is lossy, so
// the directory of a session is read from the cwd its entries carry, never
// decoded from the folder name. Subdirectories of a project folder hold
// sub-agent and tool files and are ignored.
const (
	maxSessions       = 50
	maxTitleRunes     = 80
	sessionReadWindow = 64 << 10 // bytes read from the head and from the tail of a transcript
)

// sessionFile is what the scan needs of an opened transcript. The open seam
// returns it so that tests can prove which files are opened and how much is read.
type sessionFile interface {
	io.ReaderAt
	io.Closer
}

func openSessionFile(path string) (sessionFile, error) { return os.Open(path) }

// sessionScan lists transcripts and remembers each listed session's cwd.
type sessionScan struct {
	// Seams, replaced by tests.
	getenv func(string) string
	home   func() (string, error)
	open   func(path string) (sessionFile, error)

	mu   sync.Mutex
	cwds map[string]string // session id -> cwd, refreshed by every list
}

func newSessionScan(getenv func(string) string) *sessionScan {
	return &sessionScan{getenv: getenv, home: os.UserHomeDir, open: openSessionFile, cwds: map[string]string{}}
}

// cwdOf returns the cwd a listed session was found with.
func (s *sessionScan) cwdOf(sid string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	dir, ok := s.cwds[sid]
	return dir, ok
}

// locate returns the directory to start sid's child in: the cwd its transcript
// records. A listed session is answered from memory; any other is looked up by
// reading that one transcript, never by listing everything again. The id is
// validated as a UUID before it names anything on disk. A session with no
// transcript, an unusable one, or one without a cwd is unknown.
func (s *sessionScan) locate(ctx context.Context, sid string) (string, error) {
	if !uuidRe.MatchString(sid) {
		return "", provider.ErrSessionNotFound
	}
	if dir, ok := s.cwdOf(sid); ok {
		return dir, nil
	}
	root, ok := s.configRoot()
	if !ok {
		return "", provider.ErrSessionNotFound
	}
	t, err := findTranscript(ctx, root, sid)
	if err != nil {
		return "", err
	}
	cwd, _, ok := s.read(t)
	if !ok {
		return "", provider.ErrSessionNotFound
	}
	s.mu.Lock()
	s.cwds[sid] = cwd
	s.mu.Unlock()
	return cwd, nil
}

// findTranscript looks for <root>/projects/*/<sid>.jsonl, stat-ing one candidate
// per project folder (no pattern is built from the id, so nothing in root or sid
// can act as a wildcard). sid must already be a validated UUID.
func findTranscript(ctx context.Context, root, sid string) (transcript, error) {
	projects := filepath.Join(root, "projects")
	dirs, err := os.ReadDir(projects)
	if err != nil {
		return transcript{}, provider.ErrSessionNotFound
	}
	for _, d := range dirs {
		if err := ctx.Err(); err != nil {
			return transcript{}, err
		}
		if !d.IsDir() {
			continue
		}
		path := filepath.Join(projects, d.Name(), sid+".jsonl")
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
			return transcript{path: path, project: d.Name(), sid: sid, mtime: info.ModTime(), size: info.Size()}, nil
		}
	}
	return transcript{}, provider.ErrSessionNotFound
}

// configRoot is CLAUDE_CONFIG_DIR when set, else ~/.claude.
func (s *sessionScan) configRoot() (string, bool) {
	if dir := s.getenv("CLAUDE_CONFIG_DIR"); dir != "" {
		return dir, true
	}
	home, err := s.home()
	if err != nil || home == "" {
		return "", false
	}
	return filepath.Join(home, ".claude"), true
}

type transcript struct {
	path, project, sid string
	mtime              time.Time
	size               int64
}

// transcripts finds <root>/projects/*/<uuid>.jsonl, newest first. Directory
// listings are the only thing read here; no file is opened.
func transcripts(root string) []transcript {
	projects := filepath.Join(root, "projects")
	dirs, err := os.ReadDir(projects)
	if err != nil {
		return nil
	}
	var found []transcript
	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}
		files, err := os.ReadDir(filepath.Join(projects, d.Name()))
		if err != nil {
			continue
		}
		for _, f := range files {
			stem, ok := strings.CutSuffix(f.Name(), ".jsonl")
			if !ok || !f.Type().IsRegular() || !uuidRe.MatchString(stem) {
				continue
			}
			info, err := f.Info()
			if err != nil {
				continue
			}
			found = append(found, transcript{
				path: filepath.Join(projects, d.Name(), f.Name()), project: d.Name(),
				sid: stem, mtime: info.ModTime(), size: info.Size(),
			})
		}
	}
	sort.Slice(found, func(i, j int) bool {
		if !found[i].mtime.Equal(found[j].mtime) {
			return found[i].mtime.After(found[j].mtime)
		}
		return found[i].path < found[j].path
	})
	return found
}

// list returns the newest maxSessions usable sessions, newest first. A file that
// cannot be used is skipped; it never fails the listing.
func (s *sessionScan) list(ctx context.Context) ([]provider.Session, error) {
	out := []provider.Session{}
	root, ok := s.configRoot()
	if !ok {
		return out, nil
	}
	for _, t := range transcripts(root) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if len(out) == maxSessions {
			break
		}
		cwd, title, ok := s.read(t)
		if !ok {
			continue
		}
		out = append(out, provider.Session{
			ID: t.sid, ProjectID: t.project, Directory: cwd, Title: title, Updated: t.mtime.UnixMilli(),
		})
	}
	s.mu.Lock()
	for _, o := range out {
		s.cwds[o.ID] = o.Directory
	}
	s.mu.Unlock()
	return out, nil
}

// entry is the part of a transcript line the scan looks at.
type entry struct {
	Type        string `json:"type"`
	SessionID   string `json:"sessionId"`
	CWD         string `json:"cwd"`
	IsMeta      bool   `json:"isMeta"`
	IsSidechain bool   `json:"isSidechain"`
	Summary     string `json:"summary"`
	CustomTitle string `json:"customTitle"`
	AITitle     string `json:"aiTitle"`
	Message     struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`
}

// read returns the cwd and the title of one transcript, from at most its first
// and its last sessionReadWindow bytes. ok is false when the file is unusable.
func (s *sessionScan) read(t transcript) (cwd, title string, ok bool) {
	f, err := s.open(t.path)
	if err != nil {
		return "", "", false
	}
	defer f.Close()

	head := readWindow(f, 0, t.size)
	var tail []byte
	if t.size > sessionReadWindow {
		tail = readWindow(f, t.size-sessionReadWindow, t.size)
		// The tail starts mid-line: drop the partial first line.
		if i := bytes.IndexByte(tail, '\n'); i >= 0 {
			tail = tail[i+1:]
		} else {
			tail = nil
		}
	}

	// Title sources, best first: a name the user chose, a generated one, a summary (older
	// Claude Code), the first real prompt, and last the first command the session ran.
	var custom, generated, summary, firstUser, firstCommand string
	for _, chunk := range [][]byte{head, tail} {
		for _, line := range bytes.Split(chunk, []byte{'\n'}) {
			var e entry
			if len(bytes.TrimSpace(line)) == 0 || json.Unmarshal(line, &e) != nil {
				continue
			}
			if e.SessionID != "" && e.SessionID != t.sid {
				continue
			}
			if cwd == "" {
				cwd = e.CWD
			}
			switch {
			case e.Type == "custom-title" && strings.TrimSpace(e.CustomTitle) != "":
				custom = e.CustomTitle // the newest one wins
			case e.Type == "ai-title" && strings.TrimSpace(e.AITitle) != "":
				generated = e.AITitle
			case e.Type == "summary" && e.Summary != "":
				summary = e.Summary
			case e.Type == "user" && firstUser == "" && !e.IsMeta && !e.IsSidechain:
				text := userText(e.Message.Content)
				if label, wrapped := commandLabel(text); wrapped {
					if firstCommand == "" {
						firstCommand = label
					}
				} else {
					firstUser = text
				}
			}
		}
	}
	if cwd == "" {
		return "", "", false
	}
	for _, t := range []string{custom, generated, summary, firstUser, firstCommand} {
		if t = oneLine(t); t != "" {
			return cwd, t, true
		}
	}
	return cwd, "", true
}

var (
	wrapperTag  = regexp.MustCompile(`^<(command-name|command-message|command-args|local-command-stdout|local-command-stderr|local-command-caveat|bash-input|bash-stdout|bash-stderr)>`)
	commandName = regexp.MustCompile(`(?s)<command-name>(.*?)</command-name>`)
	commandArgs = regexp.MustCompile(`(?s)<command-args>(.*?)</command-args>`)
	bashInput   = regexp.MustCompile(`(?s)<bash-input>(.*?)</bash-input>`)
)

// commandLabel recognises a user message Claude Code wrote for a slash command, a shell
// escape or their output, which are tags rather than a prompt. wrapped reports whether text
// is one; label is how the command reads ("/review its args", "! git status"), or empty for
// output, which names nothing.
func commandLabel(text string) (label string, wrapped bool) {
	if !wrapperTag.MatchString(strings.TrimSpace(text)) {
		return "", false
	}
	if m := commandName.FindStringSubmatch(text); m != nil {
		label = strings.TrimSpace(m[1])
		if a := commandArgs.FindStringSubmatch(text); a != nil && strings.TrimSpace(a[1]) != "" {
			label += " " + strings.TrimSpace(a[1])
		}
		return label, true
	}
	if m := bashInput.FindStringSubmatch(text); m != nil && strings.TrimSpace(m[1]) != "" {
		return "! " + strings.TrimSpace(m[1]), true
	}
	return "", true
}

// readWindow reads up to sessionReadWindow bytes at off; a short or failed read
// yields what was read (a bad file is judged by its content, not by the error).
func readWindow(f io.ReaderAt, off, size int64) []byte {
	n := size - off
	if n > sessionReadWindow {
		n = sessionReadWindow
	}
	if n <= 0 {
		return nil
	}
	buf := make([]byte, n)
	got, _ := f.ReadAt(buf, off)
	return buf[:got]
}

// userText is the first text of a user message: the content is a string, or a
// list of parts of which the first text part counts.
func userText(content json.RawMessage) string {
	var text string
	if json.Unmarshal(content, &text) == nil {
		return text
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(content, &parts) != nil {
		return ""
	}
	for _, p := range parts {
		if p.Type == "text" && p.Text != "" {
			return p.Text
		}
	}
	return ""
}

// oneLine collapses whitespace and cuts at maxTitleRunes runes.
func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > maxTitleRunes {
		return string(r[:maxTitleRunes])
	}
	return s
}
