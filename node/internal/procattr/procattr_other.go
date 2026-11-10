//go:build !windows

package procattr

import "os/exec"

// Only Windows gives a console child its own window; elsewhere there is nothing to set.
func noWindow(*exec.Cmd) {}
