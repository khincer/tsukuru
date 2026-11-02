//go:build !windows

package claude

import (
	"errors"
	"os"
	"os/exec"
	"testing"

	"tsukuru/node/internal/provider/claude/ccstub"
)

// Orphan safety needs a tree the Node owns. Where there is no tree implementation
// the child is never started, rather than started with a kill that leaks its children.
func TestStartTreeRefusedWithoutTreeOwnership(t *testing.T) {
	cmd := exec.Command("true")
	tree, err := startProc(cmd)
	if tree != nil || !errors.Is(err, errStart) || !errors.Is(err, errors.ErrUnsupported) || err.Error() != "cannot start the Claude process" {
		t.Fatalf("startProc = (%v, %v), want (nil, the fixed start text, matching ErrUnsupported)", tree, err)
	}
	if cmd.Process != nil {
		t.Fatal("the child was started")
	}
}

// The refusal reaches the session: with a runnable Claude binary, a session
// still fails with the fixed text and no process ever runs.
func TestSessionRefusedOffWindowsNeverRunsTheBinary(t *testing.T) {
	bin, logPath := stubBin(t, ccstub.Script{Steps: []ccstub.Step{ccstub.Hang()}})
	s, err := newStdioSession(spawnConfig{Bin: bin, Dir: t.TempDir(), SessionID: sidA})
	if s != nil || err == nil || err.Error() != "cannot start the Claude process" {
		t.Fatalf("newStdioSession = (%v, %v), want (nil, the fixed start text)", s, err)
	}
	if _, statErr := os.Stat(logPath); statErr == nil {
		t.Fatal("the Claude binary ran")
	}
}
