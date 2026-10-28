//go:build !linux && !windows

package claude

import "os/exec"

// startTree refuses to start the child on an OS without a tree implementation
// (a Job Object on Windows, a process group with Pdeathsig on Linux): a child
// whose descendants the Node cannot kill would break orphan safety.
func startTree(*exec.Cmd) (procTree, error) {
	return nil, errStart
}
