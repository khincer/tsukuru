//go:build windows

package claude

import (
	"errors"
	"os"
	"os/exec"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"tsukuru/node/internal/provider/claude/ccstub"
)

const stillActive = 259

func pidAlive(pid int) bool {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	var code uint32
	return windows.GetExitCodeProcess(h, &code) == nil && code == stillActive
}

func inJob(t *testing.T, proc, job windows.Handle) bool {
	t.Helper()
	var res int32
	r, _, err := procIsProcessInJob.Call(uintptr(proc), uintptr(job), uintptr(unsafe.Pointer(&res)))
	if r == 0 {
		t.Fatalf("IsProcessInJob: %v", err)
	}
	return res != 0
}

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }

func TestSessionProcessHasNoConsoleWindow(t *testing.T) {
	bin, _ := stubBin(t, ccstub.Script{Steps: []ccstub.Step{ccstub.Hang()}})
	cmd := exec.Command(bin)
	tree, err := startProc(cmd)
	if err != nil {
		t.Fatalf("startProc: %v", err)
	}
	t.Cleanup(func() { tree.kill(); tree.wait() })
	if cmd.SysProcAttr.CreationFlags&windows.CREATE_NO_WINDOW == 0 {
		t.Fatal("the session process is started without CREATE_NO_WINDOW")
	}
}

func TestProcessInJobBeforeItRuns(t *testing.T) {
	bin, logPath := stubBin(t, ccstub.Script{Steps: []ccstub.Step{ccstub.Hang()}})
	var sawJob, sawRan bool
	called := false
	beforeResume = func(proc, job windows.Handle) {
		called = true
		sawJob = inJob(t, proc, job)
		// The stub writes its log as soon as it runs: give a running process
		// a bounded window to show itself. A suspended one never does.
		deadline := time.Now().Add(500 * time.Millisecond)
		for time.Now().Before(deadline) && !sawRan {
			sawRan = fileExists(logPath)
			time.Sleep(10 * time.Millisecond)
		}
	}
	t.Cleanup(func() { beforeResume = nil })

	cmd := exec.Command(bin)
	cmd.Stdin = nil
	tree, err := startProc(cmd)
	if err != nil {
		t.Fatalf("startProc: %v", err)
	}
	t.Cleanup(func() { tree.kill(); tree.wait() })
	if !called {
		t.Fatal("the pre-resume point was never reached")
	}
	if !sawJob {
		t.Error("the process was not in the job before it was resumed")
	}
	if sawRan {
		t.Error("the process had already run before it was in the job")
	}
	deadline := time.Now().Add(procBound)
	for !fileExists(logPath) {
		if time.Now().After(deadline) {
			t.Fatal("the process never ran after the resume")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestJobHandleCloseKillsChildAndDescendants(t *testing.T) {
	tree, gc := startStubTree(t, true)
	jt, ok := tree.(*jobTree)
	if !ok {
		t.Fatalf("tree is a %T, want *jobTree", tree)
	}
	pid := jt.cmd.Process.Pid
	if !pidAlive(pid) || !pidAlive(gc) {
		t.Fatalf("child %d / grandchild %d not alive before the close", pid, gc)
	}
	jt.release() // closing the last job handle is what KILL_ON_JOB_CLOSE reacts to
	waitDead(t, pid, "the child")
	waitDead(t, gc, "the grandchild")
	waitReturns(t, tree)
}

func TestStartFailureAfterProcessExistsKillsIt(t *testing.T) {
	bin, _ := stubBin(t, ccstub.Script{Steps: []ccstub.Step{ccstub.Hang()}})
	cmd := exec.Command(bin)
	startFault = func() error { return errors.New("C:\\secret\\path") }
	t.Cleanup(func() { startFault = nil })
	tree, err := startProc(cmd)
	if tree != nil || err == nil || err.Error() != "cannot start the Claude process" {
		t.Fatalf("startProc = (%v, %v), want (nil, the fixed start text)", tree, err)
	}
	if cmd.Process == nil {
		t.Fatal("the fault fired before the process existed")
	}
	waitDead(t, cmd.Process.Pid, "the half-started process")
}
