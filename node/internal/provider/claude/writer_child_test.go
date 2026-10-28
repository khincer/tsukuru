package claude

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"tsukuru/node/internal/provider/claude/ccstub"
)

// The writer tests drive fake writers; these two drive the writer through a real
// stub child, so they live with the session that spawns it.

func TestWriteClosedPipeClassifiedForRespawnRealChild(t *testing.T) {
	s, _ := spawnStub(t, ccstub.Script{Steps: []ccstub.Step{ccstub.Exit(0)}})
	waitExit(t, s)
	if err := s.sendUser(context.Background(), "p"); !errors.Is(err, errPipeClosed) {
		t.Fatalf("err = %v, want errPipeClosed", err)
	}
}

// TestWriteTimeoutRetiresChildAndNeverDeliversLate drives a real child whose
// stdin pipe fills: the timeout kills it, and no later frame can reach it.
func TestWriteTimeoutRetiresChildAndNeverDeliversLate(t *testing.T) {
	s, logPath := spawnStub(t, ccstub.Script{Steps: []ccstub.Step{ccstub.BlockStdin()}})
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	err := s.sendUser(ctx, strings.Repeat("x", 8<<20)) // far beyond any pipe buffer
	if !errors.Is(err, errWriteTimeout) || err.Error() != "the Claude process did not accept input" {
		t.Fatalf("err = %v, want the fixed write-timeout text", err)
	}
	waitExit(t, s) // returns only if the child was killed
	if err := s.sendUser(context.Background(), "later"); !errors.Is(err, errPipeClosed) {
		t.Fatalf("a frame after the retirement: err = %v, want errPipeClosed", err)
	}
	if lg := readLog(t, logPath); len(lg.Stdin) != 0 {
		t.Fatalf("the blocked child logged %d stdin lines", len(lg.Stdin))
	}
}
