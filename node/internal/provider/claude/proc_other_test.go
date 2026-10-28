//go:build !linux && !windows

package claude

import (
	"errors"
	"os/exec"
	"testing"
)

// Orphan safety needs a tree the Node owns. Where there is no tree implementation
// the child is never started, rather than started with a kill that leaks its children.
func TestStartTreeRefusedWithoutTreeOwnership(t *testing.T) {
	cmd := exec.Command("true")
	tree, err := startProc(cmd)
	if tree != nil || !errors.Is(err, errStart) {
		t.Fatalf("startProc = (%v, %v), want (nil, the fixed start text)", tree, err)
	}
	if cmd.Process != nil {
		t.Fatal("the child was started")
	}
}
