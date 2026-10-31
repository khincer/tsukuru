package nodeapp

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tsukuru/node/internal/provider/claude/ccstub"
)

// A permission mode the Node does not allow is a configuration refusal (n5): exit 2 before the
// store opens, before anything binds and before the Claude binary is probed. The text names
// the two allowed values and never the rejected one.
func TestRunBadPermissionModeExit2BeforeStore(t *testing.T) {
	for _, mode := range []string{"bypassPermissions", "plan", "auto", "dontAsk", "AcceptEdits", "garbage-mode-x"} {
		t.Run(mode, func(t *testing.T) {
			bin, log := stubBin(t, ccstub.Script{})
			db := dbFile(t)
			addr := freeAddr(t)
			n := start(t, claudeEnv(t, bin, map[string]string{
				"TSUKURU_CLAUDE_PERMISSION_MODE": mode, "TSUKURU_DB_PATH": db, "TSUKURU_ADDR": addr,
			}))
			if code := n.exit(); code != 2 {
				t.Fatalf("exit %d, want 2; stderr:\n%s", code, n.out)
			}
			out := n.out.String()
			for _, want := range []string{"TSUKURU_CLAUDE_PERMISSION_MODE", "default", "acceptEdits"} {
				if !strings.Contains(out, want) {
					t.Errorf("the refusal does not mention %q:\n%s", want, out)
				}
			}
			if strings.Contains(out, mode) {
				t.Errorf("the refusal echoes the rejected value:\n%s", out)
			}
			for _, bad := range []string{"tsukuru: open", "tsukuru: pair", "#code=", fixedToken} {
				if strings.Contains(out, bad) {
					t.Errorf("output contains %q:\n%s", bad, out)
				}
			}
			if _, err := os.Stat(filepath.Dir(db)); err == nil {
				t.Error("the DB dir exists: the store opened before the mode was refused")
			}
			if _, err := os.Stat(log); err == nil {
				t.Error("the Claude binary was probed before the mode was refused")
			}
			if !refused(addr) {
				t.Error("something listens on the chosen port")
			}
		})
	}
}

// Unset, default and acceptEdits get through startup: the Node binds and prints its lines.
func TestPermissionModeDefaultAndAcceptEditsAccepted(t *testing.T) {
	for _, mode := range []string{"", "default", "acceptEdits"} {
		t.Run("["+mode+"]", func(t *testing.T) {
			bin, _ := stubBin(t, ccstub.Script{})
			n := start(t, claudeEnv(t, bin, map[string]string{"TSUKURU_CLAUDE_PERMISSION_MODE": mode}))
			n.open()
			n.cancel()
			if code := n.exit(); code != 0 {
				t.Errorf("exit %d, want 0; stderr:\n%s", code, n.out)
			}
		})
	}
}

// The variable belongs to the claude provider: with any other provider it is not read, so a
// value that would be refused for claude does not stop the Node.
func TestPermissionModeIgnoredWhenProviderNotClaude(t *testing.T) {
	n := start(t, map[string]string{"TSUKURU_PROVIDER": "fake", "TSUKURU_CLAUDE_PERMISSION_MODE": "bypassPermissions"})
	n.open()
	n.cancel()
	if code := n.exit(); code != 0 {
		t.Errorf("exit %d, want 0; stderr:\n%s", code, n.out)
	}
}
