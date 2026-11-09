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

// kinded is a refusal whose text stays exactly msg and which also matches kind (errors.Is),
// so the Router can report its fixed reason. base, when set, is what it unwraps to.
type kinded struct {
	msg  string
	kind error
	base error
}

func (e *kinded) Error() string        { return e.msg }
func (e *kinded) Is(target error) bool { return target == e.kind }
func (e *kinded) Unwrap() error        { return e.base }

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
	return argv(mode, "--resume", sessionID)
}

// buildNewArgv is the argument list of a child that starts a new session: the resume list
// without --resume, so the CLI mints the id and reports it in system/init.
func buildNewArgv(mode string) ([]string, error) { return argv(mode) }

// argv is the fixed list with resume (nothing, or --resume and a validated id) in place.
func argv(mode string, resume ...string) ([]string, error) {
	switch mode {
	case "", "default":
		mode = "default"
	case "acceptEdits":
	default:
		return nil, errMode
	}
	out := []string{"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose"}
	out = append(out, resume...)
	return append(out, "--permission-mode", mode, "--permission-prompt-tool", "stdio"), nil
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

// hostSettingVars are dropped, besides the CLAUDE_CODE_* and CLAUDE_AGENT_SDK_*
// prefixes, when the Node itself runs inside a Claude host (see nestedDrop).
var hostSettingVars = map[string]bool{"CLAUDE_PID": true, "AI_AGENT": true, "CLAUDE_EFFORT": true}

// nestedKeep lists the CLAUDE_CODE_* user settings that pass even inside a host:
// provider selection, the token login (`claude setup-token`), auth skipping,
// output size and the DISABLE_* switches.
func nestedKeep(name string) bool {
	const skip = "CLAUDE_CODE_SKIP_"
	switch name {
	case "CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_VERTEX", "CLAUDE_CODE_USE_FOUNDRY", "CLAUDE_CODE_MAX_OUTPUT_TOKENS",
		"CLAUDE_CODE_OAUTH_TOKEN":
		return true
	}
	return strings.HasPrefix(name, "CLAUDE_CODE_DISABLE_") ||
		strings.HasPrefix(name, skip) && strings.HasSuffix(name[len(skip):], "_AUTH")
}

// nestedDrop reports whether an upper-case name is a host setting to drop when
// the Node is nested. A host (the desktop app, an SDK agent) passes many such
// names, and new ones appear, so inside a host the rule is by prefix.
func nestedDrop(name string) bool {
	if nestedKeep(name) {
		return false
	}
	return hostSettingVars[name] || strings.HasPrefix(name, "CLAUDE_CODE_") || strings.HasPrefix(name, "CLAUDE_AGENT_SDK_")
}

// childEnv filters the environment handed to the agent binary (the version
// probe and every session child). It always drops every TSUKURU_* name (the
// Node's token and passwords) and the host-session names above. When the Node
// itself runs inside a Claude host (CLAUDECODE is present) it also drops the
// host settings of nestedDrop; a Node started from a terminal keeps them, since
// they are then the user's own. ANTHROPIC_* and CLAUDE_CONFIG_DIR always pass.
// Names are matched case-insensitively because Windows names are. Values are
// never read, logged or returned anywhere else.
func childEnv(env []string) []string {
	nested := false
	for _, kv := range env {
		if name, _, _ := strings.Cut(kv, "="); strings.EqualFold(name, "CLAUDECODE") {
			nested = true
		}
	}
	kept := make([]string, 0, len(env))
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		name = strings.ToUpper(name)
		if strings.HasPrefix(name, "TSUKURU_") || hostSessionVars[name] || nested && nestedDrop(name) {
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
