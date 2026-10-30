package claude

import (
	"errors"
	"regexp"
	"strings"

	"tsukuru/node/internal/provider"
)

var (
	errStart   = errors.New("cannot start the Claude process")
	errDirGone = errors.New("session directory is gone")
	errMode    = errors.New("unsupported permission mode")
)

var uuidRe = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// buildArgv returns the fixed argument list of a session child. The only
// variable parts are a UUID-validated session id and one of two permission
// modes (an allow-list: empty means "default"). The prompt never appears
// here; it travels on stdin. A session id that is not a UUID is refused as
// an unknown session, so a crafted id can never become a flag.
func buildArgv(sessionID, mode string) ([]string, error) {
	if !uuidRe.MatchString(sessionID) {
		return nil, provider.ErrSessionNotFound
	}
	switch mode {
	case "", "default":
		mode = "default"
	case "acceptEdits":
	default:
		return nil, errMode
	}
	return []string{
		"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose",
		"--resume", sessionID, "--permission-mode", mode, "--permission-prompt-tool", "stdio",
	}, nil
}

// hostSessionVars are set by a host that is itself a Claude Code session
// (for example the desktop app). A child must not believe it is nested in
// that session, so they are dropped like the TSUKURU_* names.
var hostSessionVars = map[string]bool{
	"CLAUDECODE":                   true,
	"CLAUDE_PID":                   true,
	"CLAUDE_CODE_SESSION_ID":       true,
	"CLAUDE_CODE_HOST_SESSION_ID":  true,
	"CLAUDE_CODE_CHILD_SESSION":    true,
	"CLAUDE_CODE_ENTRYPOINT":       true,
	"CLAUDE_CODE_SESSION_ATTENDED": true,
	"CLAUDE_CODE_MESSAGING_SOCKET": true,
	"CLAUDE_CODE_MESSAGING_TOKEN":  true,
}

// childEnv filters the environment handed to the agent binary (the version
// probe and every session child). It drops every TSUKURU_* name (the Node's
// token and passwords) and the host-session names above; everything else,
// including CLAUDE_CONFIG_DIR and the login variables, passes. Names are
// matched case-insensitively because Windows names are. Values are never
// read, logged or returned anywhere else.
func childEnv(env []string) []string {
	kept := make([]string, 0, len(env))
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		name = strings.ToUpper(name)
		if strings.HasPrefix(name, "TSUKURU_") || hostSessionVars[name] {
			continue
		}
		kept = append(kept, kv)
	}
	return kept
}

// procTree is a started child together with every process it spawns: a Job
// Object on Windows (proc_windows.go); every other OS refuses to start the
// child (proc_other.go).
type procTree interface {
	// kill ends the child and all its descendants; it is idempotent and safe
	// to call before, during or after wait.
	kill()
	// wait blocks until the child has ended, ends any descendant it left
	// behind, and returns its exit code (-1 when the code is unknown). It may
	// be called more than once.
	wait() int
}

// startProc starts cmd as the root of an owned process tree. It is a
// variable so tests can observe it. Any failure returns errStart, never the
// underlying error (it can carry the binary path).
var startProc = startTree
