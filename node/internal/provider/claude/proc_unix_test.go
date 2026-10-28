//go:build linux

package claude

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// pidAlive reports whether pid is a live process. A zombie (killed but not
// yet reaped by init) counts as gone.
func pidAlive(pid int) bool {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return false
	}
	s := string(b)
	i := strings.LastIndexByte(s, ')')
	return i >= 0 && len(s) > i+2 && s[i+2] != 'Z'
}

func TestLinuxStartSetsSetpgidAndPdeathsig(t *testing.T) {
	cmd := exec.Command("true")
	configure(cmd)
	a := cmd.SysProcAttr
	if a == nil || !a.Setpgid || a.Pgid != 0 {
		t.Fatalf("SysProcAttr = %+v, want Setpgid with a fresh group", a)
	}
	if a.Pdeathsig != syscall.SIGKILL {
		t.Fatalf("Pdeathsig = %v, want SIGKILL", a.Pdeathsig)
	}
}

func TestLinuxChildLeadsItsOwnGroup(t *testing.T) {
	tree, _ := startStubTree(t, false)
	gt, ok := tree.(*groupTree)
	if !ok {
		t.Fatalf("tree is a %T, want *groupTree", tree)
	}
	pid := gt.cmd.Process.Pid
	if pg, err := syscall.Getpgid(pid); err != nil || pg != pid {
		t.Fatalf("Getpgid(%d) = %d, %v; want the child to lead its own group", pid, pg, err)
	}
}
