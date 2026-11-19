//go:build windows

package procattr

import (
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
)

// The desktop app is a GUI process with no console, so Windows gives every console child
// (git, gh, claude) a console window of its own unless it is created with CREATE_NO_WINDOW.
// Pipes and the null device still work: the child just has no window to show.
func noWindow(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_NO_WINDOW
}
