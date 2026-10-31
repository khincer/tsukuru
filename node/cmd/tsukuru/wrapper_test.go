package main

import (
	"bufio"
	"context"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"tsukuru/node/internal/events"
)

// The wrapper's observable behaviour (exit codes, stderr lines, stdin `pair` re-mint) is
// pinned through the real binary, so it holds whether run lives in this package or behind
// nodeapp.Run.

var (
	wrapperOpenRe = regexp.MustCompile(`(?m)^tsukuru: open (http://127\.0\.0\.1:\d+)/$`)
	wrapperPairRe = regexp.MustCompile(`(?m)^tsukuru: pair (http://127\.0\.0\.1:\d+)/#code=([A-HJKMNP-TV-Z2-9]{8})$`)
)

// wrapperBinary builds this package into the test's temp dir and returns the executable.
func wrapperBinary(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "tsukuru.exe")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	return bin
}

// wrapperCmd is the binary with a controlled environment: the fake provider, a random
// loopback port and a fresh DB, unless env overrides them.
func wrapperCmd(t *testing.T, bin string, env map[string]string) *exec.Cmd {
	t.Helper()
	all := map[string]string{
		"TSUKURU_PROVIDER": "fake", "TSUKURU_ADDR": "127.0.0.1:0", "TSUKURU_TOKEN": "",
		"TSUKURU_ALLOWED_ORIGINS": "", "TSUKURU_WEB_DIR": "",
		"TSUKURU_DB_PATH": filepath.Join(t.TempDir(), "tsukuru.db"),
	}
	for k, v := range env {
		all[k] = v
	}
	cmd := exec.Command(bin)
	cmd.Env = os.Environ()
	for k, v := range all {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	return cmd
}

// exitCode runs cmd to completion and returns its exit code and stderr.
func exitCode(t *testing.T, cmd *exec.Cmd) (int, string) {
	t.Helper()
	var stderr strings.Builder
	cmd.Stderr = &stderr
	done := make(chan error, 1)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err == nil {
			return 0, stderr.String()
		}
		ee, ok := err.(*exec.ExitError)
		if !ok {
			t.Fatal(err)
		}
		return ee.ExitCode(), stderr.String()
	case <-time.After(30 * time.Second):
		cmd.Process.Kill()
		t.Fatalf("process did not exit; stderr:\n%s", stderr.String())
		return -1, ""
	}
}

func TestWrapperExitCodeAndStderrIdentical(t *testing.T) {
	bin := wrapperBinary(t)

	t.Run("config refused exits 2 and prints no open or pair line", func(t *testing.T) {
		code, stderr := exitCode(t, wrapperCmd(t, bin, map[string]string{"TSUKURU_ADDR": "0.0.0.0:7878"}))
		if code != 2 {
			t.Fatalf("exit = %d, want 2; stderr:\n%s", code, stderr)
		}
		if !strings.Contains(stderr, "level=ERROR msg=config") || !strings.Contains(stderr, `TSUKURU_ADDR host \"0.0.0.0\" must be 127.0.0.1 or ::1`) {
			t.Errorf("stderr lacks the config refusal:\n%s", stderr)
		}
		if strings.Contains(stderr, "tsukuru: open") || strings.Contains(stderr, "tsukuru: pair") {
			t.Errorf("a refused config printed an open or pair line:\n%s", stderr)
		}
	})

	t.Run("lease held exits 3 and mints no code", func(t *testing.T) {
		db := filepath.Join(t.TempDir(), "tsukuru.db")
		st, err := events.Open(db)
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		if err := st.AcquireLease(context.Background(), events.NewInstanceID(), os.Getpid()); err != nil {
			t.Fatal(err)
		}
		code, stderr := exitCode(t, wrapperCmd(t, bin, map[string]string{"TSUKURU_DB_PATH": db}))
		if code != 3 {
			t.Fatalf("exit = %d, want 3; stderr:\n%s", code, stderr)
		}
		if !strings.Contains(stderr, "level=ERROR msg=lease") {
			t.Errorf("stderr lacks the lease refusal:\n%s", stderr)
		}
		if strings.Contains(stderr, "tsukuru: open") || strings.Contains(stderr, "#code=") {
			t.Errorf("a refused Node printed an open or pair line:\n%s", stderr)
		}
	})

	t.Run("listen failure exits 1", func(t *testing.T) {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		code, stderr := exitCode(t, wrapperCmd(t, bin, map[string]string{"TSUKURU_ADDR": l.Addr().String()}))
		if code != 1 {
			t.Fatalf("exit = %d, want 1; stderr:\n%s", code, stderr)
		}
		if !strings.Contains(stderr, "level=ERROR msg=listen") || strings.Contains(stderr, "#code=") {
			t.Errorf("stderr = \n%s", stderr)
		}
	})

	t.Run("running Node prints open and pair lines and re-mints on stdin pair", func(t *testing.T) {
		cmd := wrapperCmd(t, bin, nil)
		in, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		errPipe, err := cmd.StderrPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		defer func() { cmd.Process.Kill(); cmd.Wait() }()

		var mu sync.Mutex
		var buf strings.Builder
		go func() {
			sc := bufio.NewScanner(errPipe)
			for sc.Scan() {
				mu.Lock()
				buf.WriteString(sc.Text() + "\n")
				mu.Unlock()
			}
			io.Copy(io.Discard, errPipe)
		}()
		snapshot := func() string { mu.Lock(); defer mu.Unlock(); return buf.String() }
		waitFor := func(what string, ok func(string) bool) string {
			t.Helper()
			deadline := time.Now().Add(30 * time.Second)
			for time.Now().Before(deadline) {
				if s := snapshot(); ok(s) {
					return s
				}
				time.Sleep(20 * time.Millisecond)
			}
			t.Fatalf("timed out waiting for %s; stderr:\n%s", what, snapshot())
			return ""
		}

		s := waitFor("the first pair line", func(s string) bool { return wrapperPairRe.MatchString(s) })
		open := wrapperOpenRe.FindStringSubmatch(s)
		first := wrapperPairRe.FindStringSubmatch(s)
		if open == nil || open[1] != first[1] {
			t.Fatalf("open line %v does not name the pair base %q:\n%s", open, first[1], s)
		}
		if n := len(wrapperPairRe.FindAllString(s, -1)); n != 1 {
			t.Fatalf("pair lines at startup = %d, want 1:\n%s", n, s)
		}

		if _, err := io.WriteString(in, "noise\npair\n"); err != nil {
			t.Fatal(err)
		}
		s = waitFor("the re-minted pair line", func(s string) bool { return len(wrapperPairRe.FindAllString(s, -1)) == 2 })
		all := wrapperPairRe.FindAllStringSubmatch(s, -1)
		if all[1][1] != first[1] || all[1][2] == first[2] {
			t.Errorf("re-mint = %v after %v, want the same base and a new code", all[1], first)
		}
	})
}
