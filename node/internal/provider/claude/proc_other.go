//go:build !windows

package claude

import "os/exec"

// startTree refuses to start the child on every OS but Windows, where the tree
// is a Job Object: a child whose descendants the Node cannot kill would break
// orphan safety.
func startTree(*exec.Cmd) (procTree, error) {
	return nil, errStart
}
