// Package procattr holds the process attributes every child the Node starts must carry.
package procattr

import "os/exec"

// NoWindow keeps a console child from opening its own console window.
func NoWindow(cmd *exec.Cmd) { noWindow(cmd) }
