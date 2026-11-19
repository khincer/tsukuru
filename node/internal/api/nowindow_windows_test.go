//go:build windows

package api

import (
	"context"
	"testing"

	"golang.org/x/sys/windows"
)

// The desktop app is a GUI process with no console: a console child started without
// CREATE_NO_WINDOW opens its own window, which flashes on every project and session screen.
func TestGitRunsWithoutAConsoleWindow(t *testing.T) {
	cmd := gitCmd(context.Background(), t.TempDir(), "status")
	if cmd.SysProcAttr == nil || cmd.SysProcAttr.CreationFlags&windows.CREATE_NO_WINDOW == 0 {
		t.Fatal("git is started without CREATE_NO_WINDOW")
	}
}
