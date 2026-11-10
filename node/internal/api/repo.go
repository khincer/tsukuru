package api

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"tsukuru/node/internal/procattr"
)

// cleanOrigin reduces a remote URL to what is safe to show: scheme, host, port and path. A
// userinfo (user, password, token), a query and a fragment can all carry a credential, so they are
// dropped; scp-style `[user@]host:path` becomes `host/path`. A local path cannot carry one and is
// kept. Anything that does not parse is refused rather than passed through raw.
func cleanOrigin(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" || strings.IndexFunc(s, unicode.IsControl) >= 0 {
		return "", false
	}
	if strings.Contains(s, "://") {
		u, err := url.Parse(s)
		if err != nil {
			return "", false
		}
		if u.Scheme == "file" && u.Host == "" && u.User == nil {
			return "file://" + u.EscapedPath(), true
		}
		if u.Hostname() == "" {
			return "", false
		}
		u.User, u.RawQuery, u.ForceQuery, u.Fragment, u.RawFragment = nil, "", false, "", ""
		return u.String(), true
	}
	if isLocalPath(s) {
		return s, true
	}
	// scp-style: the user (and anything like a password) ends at the last '@' before the first '/'
	rest := s
	head, _, _ := strings.Cut(s, "/")
	if at := strings.LastIndexByte(head, '@'); at >= 0 {
		rest = s[at+1:]
	}
	host, path, found := strings.Cut(rest, ":")
	if !found {
		if strings.Contains(s, "@") { // a user with no host:path is not a remote git understands
			return "", false
		}
		return s, true // a bare relative path
	}
	if host == "" || path == "" || strings.ContainsAny(host, "/@") {
		return "", false
	}
	return host + "/" + strings.TrimPrefix(path, "/"), true
}

// isLocalPath says whether a remote without "://" is a path on disk rather than scp-style: git
// reads a colon as host:path only when no slash comes before it, and a drive letter is a path.
func isLocalPath(s string) bool {
	if strings.HasPrefix(s, "/") || strings.HasPrefix(s, ".") || strings.Contains(s, `\`) {
		return true
	}
	if len(s) >= 2 && s[1] == ':' && ('a' <= s[0]|0x20 && s[0]|0x20 <= 'z') && (len(s) == 2 || s[2] == '/') {
		return true
	}
	colon := strings.IndexByte(s, ':')
	slash := strings.IndexByte(s, '/')
	return colon >= 0 && slash >= 0 && slash < colon
}

// --- GET /projects/{id}/repo ------------------------------------------------------------------

const (
	repoCallTimeout = 5 * time.Second // per git call; a slow repository costs one field, not the answer
	repoWaitDelay   = time.Second     // a grandchild holding stdout cannot keep Wait from returning
	repoMaxOutput   = 16 << 10        // every field is one short line; more means something is wrong
)

var errRepoOutput = errors.New("output too long")

// ghProgram is the gh looked up on PATH (a test points it at a fake); ghTimeout bounds its one call,
// which may reach the network.
var (
	ghProgram = "gh"
	ghTimeout = 5 * time.Second
)

// repoSummary is RepoSummary in protocol/openapi.yaml. Every field but Git is filled only when its
// own call succeeds, so a failing sub-call leaves its field absent and never fails the response.
type repoSummary struct {
	Git        bool          `json:"git"`
	Origin     string        `json:"origin,omitempty"`
	Branch     string        `json:"branch,omitempty"`
	Base       string        `json:"base,omitempty"`
	Ahead      *int          `json:"ahead,omitempty"`
	Behind     *int          `json:"behind,omitempty"`
	Identity   *repoIdentity `json:"identity,omitempty"`
	GitHubUser string        `json:"github_user,omitempty"`
	Stashes    *int          `json:"stashes,omitempty"`
	Tags       string        `json:"tags,omitempty"`
	LastCommit *repoCommit   `json:"last_commit,omitempty"`
}

type repoIdentity struct {
	Name  string `json:"name,omitempty"`
	Email string `json:"email,omitempty"`
}

type repoCommit struct {
	Hash    string `json:"hash"`
	Subject string `json:"subject"`
	Author  string `json:"author"`
	Time    string `json:"time"`
}

// capWriter keeps at most max bytes and remembers that more came.
type capWriter struct {
	b    bytes.Buffer
	max  int
	over bool
}

func (c *capWriter) Write(p []byte) (int, error) {
	if room := c.max - c.b.Len(); len(p) > room {
		c.over = true
		p = p[:max(room, 0)]
	}
	c.b.Write(p)
	return len(p), nil
}

// bounded runs cmd under the repo call limits and returns its trimmed stdout. stderr is discarded.
func bounded(cmd *exec.Cmd) (string, error) {
	var out capWriter
	out.max = repoMaxOutput
	cmd.Stdout, cmd.Stderr, cmd.WaitDelay = &out, nil, repoWaitDelay
	if err := cmd.Run(); err != nil {
		return "", err
	}
	if out.over {
		return "", errRepoOutput
	}
	return strings.TrimSpace(out.b.String()), nil
}

// repoGit is one read-only git call in dir with gitCmd's hardening.
func repoGit(ctx context.Context, dir string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, repoCallTimeout)
	defer cancel()
	return bounded(gitCmd(ctx, dir, args...))
}

// repoConfig reads one config key. Unlike every other call it keeps the user's global and system
// config, because that is where an identity and init.defaultBranch live; `git config --get` only
// reads files, so no helper, pager or hook can run.
func repoConfig(ctx context.Context, dir, key string) string {
	ctx, cancel := context.WithTimeout(ctx, repoCallTimeout)
	defer cancel()
	cmd := gitCmd(ctx, dir, "config", "--get", key)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	v, _ := bounded(cmd)
	return v
}

// exitCode is the exit status of a git that ran and failed, or -1 for anything else.
func exitCode(err error) int {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	return -1
}

// projectRepo answers the repository summary of a registered project. Nothing is fetched or
// written; nothing git prints reaches a log line or an error message.
func (h *handlers) projectRepo(w http.ResponseWriter, r *http.Request) {
	p, found, err := h.st.Project(r.Context(), r.PathValue("project_id"))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	if !found {
		writeErr(w, 404, "unknown_project", "no such project")
		return
	}
	ctx, dir := r.Context(), p.Path
	if _, err := repoGit(ctx, dir, "rev-parse", "--git-dir"); err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			writeErr(w, 503, "git_unavailable", "git is not on PATH")
			return
		}
		writeJSON(w, 200, repoSummary{})
		return
	}
	s := repoSummary{Git: true}
	gh := make(chan string, 1) // gh may reach the network: it runs beside the git calls
	go func() { gh <- ghUser(ctx, dir) }()
	if v, err := repoGit(ctx, dir, "remote", "get-url", "origin"); err == nil {
		if o, ok := cleanOrigin(v); ok {
			s.Origin = h.label(o)
		}
	}
	if v, err := repoGit(ctx, dir, "symbolic-ref", "--quiet", "--short", "HEAD"); err == nil {
		s.Branch = h.label(v)
	}
	if v, err := repoGit(ctx, dir, "rev-parse", "--abbrev-ref", "--symbolic-full-name", "@{u}"); err == nil && v != "" {
		s.Base = h.label(v)
		if v, err := repoGit(ctx, dir, "rev-list", "--left-right", "--count", "@{u}...HEAD"); err == nil {
			if f := strings.Fields(v); len(f) == 2 {
				behind, e1 := strconv.Atoi(f[0])
				ahead, e2 := strconv.Atoi(f[1])
				if e1 == nil && e2 == nil {
					s.Ahead, s.Behind = &ahead, &behind
				}
			}
		}
	} else if v := repoConfig(ctx, dir, "init.defaultBranch"); v != "" {
		s.Base = h.label(v)
	}
	if id := (repoIdentity{h.label(repoConfig(ctx, dir, "user.name")), h.label(repoConfig(ctx, dir, "user.email"))}); id != (repoIdentity{}) {
		s.Identity = &id
	}
	s.Stashes = stashCount(ctx, dir)
	if v, err := repoGit(ctx, dir, "describe", "--tags", "--abbrev=0"); err == nil {
		s.Tags = h.label(v)
	}
	if v, err := repoGit(ctx, dir, "log", "-1", "--format=%h%x00%s%x00%an%x00%aI"); err == nil {
		if f := strings.Split(v, "\x00"); len(f) == 4 {
			if at, err := time.Parse(time.RFC3339, f[3]); err == nil {
				s.LastCommit = &repoCommit{h.label(f[0]), h.label(f[1]), h.label(f[2]), at.UTC().Format(time.RFC3339)}
			}
		}
	}
	s.GitHubUser = <-gh
	writeJSON(w, 200, s)
}

// ghLogin is a GitHub login: anything else gh prints (a token, an error, a prompt) is dropped.
var ghLogin = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,38}$`)

// ghUser is the login gh is signed in as, or "" when gh is not on PATH, is signed out, fails, is
// slow or prints anything but a login. No token is passed to it, its stderr is discarded and its
// output is reduced to the login, so nothing else it knows can reach an answer or a log.
func ghUser(ctx context.Context, dir string) string {
	path, err := exec.LookPath(ghProgram)
	if err != nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, ghTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "api", "user", "--jq", ".login")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GH_PROMPT_DISABLED=1", "GH_NO_UPDATE_NOTIFIER=1", "NO_COLOR=1")
	procattr.NoWindow(cmd)
	v, err := bounded(cmd)
	if err != nil || !ghLogin.MatchString(v) {
		return ""
	}
	return v
}

// stashCount is the number of `git stash list` entries, counted without listing them: 0 when the
// stash ref does not exist, nil when git could not tell.
func stashCount(ctx context.Context, dir string) *int {
	if _, err := repoGit(ctx, dir, "reflog", "exists", "refs/stash"); err != nil {
		if exitCode(err) == 1 {
			return new(int)
		}
		return nil
	}
	v, err := repoGit(ctx, dir, "rev-list", "--walk-reflogs", "--count", "refs/stash")
	if err != nil {
		return nil
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return nil
	}
	return &n
}
