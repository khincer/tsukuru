//go:build windows

package claude

import (
	"os/exec"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"

	"tsukuru/node/internal/procattr"
)

var (
	procNtResumeProcess = windows.NewLazySystemDLL("ntdll.dll").NewProc("NtResumeProcess")
	procIsProcessInJob  = windows.NewLazySystemDLL("kernel32.dll").NewProc("IsProcessInJob")
)

// Test seams; nil in production.
var (
	// startFault fails the start after the process exists but before it is
	// assigned to the job.
	startFault func() error
	// beforeResume runs after the process joined the job and before it runs.
	beforeResume func(proc, job windows.Handle)
)

// jobTree owns a child and its descendants through a Job Object created with
// KILL_ON_JOB_CLOSE. The child is created suspended, assigned to the job and
// only then resumed, so it can never run (or spawn anything) outside the job.
// There is deliberately no assign-after-start fallback: a child that cannot
// be placed in the job is killed and the start fails.
type jobTree struct {
	cmd *exec.Cmd

	mu       sync.Mutex // guards the handles and released
	job      windows.Handle
	proc     windows.Handle
	released bool

	waitOnce sync.Once
	code     int
}

func (*jobTree) ownsTree() {}

func startTree(cmd *exec.Cmd) (procTree, error) {
	job, err := newKillOnCloseJob()
	if err != nil {
		return nil, errStart
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_SUSPENDED
	procattr.NoWindow(cmd)
	if err := cmd.Start(); err != nil {
		_ = windows.CloseHandle(job)
		return nil, errStart
	}
	t := &jobTree{cmd: cmd, job: job}
	if err := t.adopt(); err != nil {
		_ = cmd.Process.Kill() // still suspended: nothing else exists yet
		_ = cmd.Wait()
		t.release()
		return nil, errStart
	}
	return t, nil
}

func newKillOnCloseJob() (windows.Handle, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0, err
	}
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	_, err = windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)))
	if err != nil {
		_ = windows.CloseHandle(job)
		return 0, err
	}
	return job, nil
}

// adopt places the suspended child in the job, then resumes it.
func (t *jobTree) adopt() error {
	const access = windows.PROCESS_SET_QUOTA | windows.PROCESS_TERMINATE |
		windows.PROCESS_SUSPEND_RESUME | windows.PROCESS_QUERY_LIMITED_INFORMATION | windows.SYNCHRONIZE
	h, err := windows.OpenProcess(access, false, uint32(t.cmd.Process.Pid))
	if err != nil {
		return err
	}
	t.proc = h
	if startFault != nil {
		if err := startFault(); err != nil {
			return err
		}
	}
	if err := windows.AssignProcessToJobObject(t.job, h); err != nil {
		return err
	}
	if beforeResume != nil {
		beforeResume(h, t.job)
	}
	// NtResumeProcess returns an NTSTATUS: 0 is success.
	if r, _, _ := procNtResumeProcess.Call(uintptr(h)); r != 0 {
		return syscall.EINVAL
	}
	return nil
}

// kill terminates every process in the job. After the handles are released
// there is nothing left to kill, and a closed handle is never touched.
func (t *jobTree) kill() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.released {
		return
	}
	_ = windows.TerminateJobObject(t.job, 1)
}

// release closes the handles. Closing the job handle kills whatever the child
// left running (KILL_ON_JOB_CLOSE). It is idempotent.
func (t *jobTree) release() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.released {
		return
	}
	t.released = true
	if t.proc != 0 {
		_ = windows.CloseHandle(t.proc)
	}
	_ = windows.CloseHandle(t.job)
}

func (t *jobTree) wait() int {
	t.waitOnce.Do(func() {
		_ = t.cmd.Wait()
		t.code = -1
		if ps := t.cmd.ProcessState; ps != nil {
			t.code = ps.ExitCode()
		}
		t.release()
	})
	return t.code
}
