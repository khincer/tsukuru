//go:build !windows

package claude

import (
	"errors"
	"os/exec"
)

// errNoTree is errStart, same text, also matching errors.ErrUnsupported: this OS cannot own
// the child's process tree.
var errNoTree = &kinded{msg: errStart.Error(), kind: errors.ErrUnsupported, base: errStart}

// startTree refuses to start the child on every OS but Windows, where the tree
// is a Job Object: a child whose descendants the Node cannot kill would break
// orphan safety.
func startTree(*exec.Cmd) (procTree, error) {
	return nil, errNoTree
}
