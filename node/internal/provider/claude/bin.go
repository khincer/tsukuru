package claude

import (
	"errors"
	"strings"
)

// errShim is the refusal for a resolved binary that is a batch shim. A
// .cmd/.bat file cannot be spawned safely without a shell, and npm installs
// Claude Code as such a shim. The text never carries the path or any
// environment value.
var errShim error = &kinded{msg: "TSUKURU_CLAUDE_BIN must be the native claude executable, not a .cmd/.bat shim such as npm's claude.cmd",
	kind: errors.ErrUnsupported}

// resolveBin returns the executable to run: TSUKURU_CLAUDE_BIN when set, else
// the PATH lookup of "claude". The shim check applies to that resolved path
// (case-insensitive extension), so a shim found through PATH is refused like
// one named by the variable. A failed lookup is the single version refusal.
func resolveBin(getenv func(string) string, lookPath func(string) (string, error)) (string, error) {
	bin := strings.TrimSpace(getenv("TSUKURU_CLAUDE_BIN"))
	if bin == "" {
		found, err := lookPath("claude")
		if err != nil {
			return "", errVersion // never wrap err: it can carry PATH text
		}
		bin = found
	}
	if isShim(bin) {
		return "", errShim
	}
	return bin, nil
}

func isShim(path string) bool {
	p := strings.ToLower(strings.TrimSpace(path))
	return strings.HasSuffix(p, ".cmd") || strings.HasSuffix(p, ".bat")
}
