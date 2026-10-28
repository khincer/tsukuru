package claude

import (
	"errors"
	"os/exec"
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

// procTree is a started child. S1c2 replaces the plain implementation with
// one that owns the whole process tree (Job Object / process group).
type procTree interface {
	// kill ends the child; it is idempotent.
	kill()
	// wait blocks until the child has ended and returns its exit code
	// (-1 when it was killed or the code is unknown).
	wait() int
}

// startProc starts cmd. It is a variable so the tree-owning version can be
// swapped in, and so tests can observe it.
var startProc = func(cmd *exec.Cmd) (procTree, error) {
	if err := cmd.Start(); err != nil {
		return nil, errStart // never wrap err: it can carry the path
	}
	return &plainTree{cmd: cmd}, nil
}

// plainTree kills only the direct child.
type plainTree struct{ cmd *exec.Cmd }

func (p *plainTree) kill() { _ = p.cmd.Process.Kill() }

func (p *plainTree) wait() int {
	_ = p.cmd.Wait()
	if p.cmd.ProcessState == nil {
		return -1
	}
	return p.cmd.ProcessState.ExitCode()
}
