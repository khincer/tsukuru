//go:build linux

package claude

import (
	"os/exec"
	"sync"
	"syscall"
)

// groupTree owns a child and its descendants through a process group: the
// child leads a fresh group (Setpgid), so kill(-pgid, SIGKILL) reaches every
// process it spawned that did not leave the group.
//
// Pdeathsig fires when the OS thread that started the child exits, not when
// the process does. The start must therefore never run on a goroutine that
// called runtime.LockOSThread and then ends (TestNoLockOSThreadInPackage pins
// that no code in this package locks a thread).
type groupTree struct {
	cmd *exec.Cmd
	pid int // also the group id

	mu     sync.Mutex // guards reaped
	reaped bool

	waitOnce sync.Once
	code     int
}

func (*groupTree) ownsTree() {}

// configure makes the child lead its own group and die with the Node.
func configure(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
	cmd.SysProcAttr.Pgid = 0
	cmd.SysProcAttr.Pdeathsig = syscall.SIGKILL
}

func startTree(cmd *exec.Cmd) (procTree, error) {
	configure(cmd)
	if err := cmd.Start(); err != nil {
		return nil, errStart // never wrap err: it can carry the path
	}
	return &groupTree{cmd: cmd, pid: cmd.Process.Pid}, nil
}

// kill signals the whole group. Once wait has reaped the leader and swept the
// group, the id may be reused, so nothing is signalled any more.
func (t *groupTree) kill() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.reaped {
		return
	}
	_ = syscall.Kill(-t.pid, syscall.SIGKILL)
}

func (t *groupTree) wait() int {
	t.waitOnce.Do(func() {
		_ = t.cmd.Wait()
		t.code = -1
		if ps := t.cmd.ProcessState; ps != nil {
			t.code = ps.ExitCode()
		}
		// The leader is gone; end anything it left in the group (the Linux
		// counterpart of KILL_ON_JOB_CLOSE). A group id stays reserved while
		// any member lives, and the window before reuse is negligible.
		t.mu.Lock()
		_ = syscall.Kill(-t.pid, syscall.SIGKILL)
		t.reaped = true
		t.mu.Unlock()
	})
	return t.code
}
