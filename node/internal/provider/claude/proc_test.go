//go:build linux || windows

package claude

import (
	"bufio"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"tsukuru/node/internal/provider/claude/ccstub"
)

const procBound = 30 * time.Second

// startStubTree starts the ccstub through startProc. With spawn, the stub
// first starts a grandchild and the returned pid is its pid (0 otherwise).
// The stub then stays alive reading stdin; t.Cleanup ends the whole tree.
func startStubTree(t *testing.T, spawn bool) (tree procTree, grandchild int) {
	t.Helper()
	return startStubTreeThen(t, spawn, ccstub.Hang())
}

// startStubTreeThen is startStubTree with the stub's last step chosen.
func startStubTreeThen(t *testing.T, spawn bool, last ccstub.Step) (tree procTree, grandchild int) {
	t.Helper()
	steps := []ccstub.Step{last}
	if spawn {
		steps = []ccstub.Step{ccstub.SpawnChild(), last}
	}
	bin, _ := stubBin(t, ccstub.Script{Steps: steps})
	inR, inW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin)
	cmd.Stdin, cmd.Stdout = inR, outW
	tree, err = startProc(cmd)
	_ = inR.Close()
	_ = outW.Close()
	if err != nil {
		t.Fatalf("startProc: %v", err)
	}
	t.Cleanup(func() {
		tree.kill()
		_ = cmd.Process.Kill() // keeps a failing test from hanging in wait
		tree.wait()
		_ = inW.Close()
		_ = outR.Close()
	})
	if !spawn {
		return tree, 0
	}
	pids := make(chan int, 1)
	go func() {
		sc := bufio.NewScanner(outR)
		for sc.Scan() {
			var m struct {
				Subtype string `json:"subtype"`
				PID     int    `json:"pid"`
			}
			if json.Unmarshal(sc.Bytes(), &m) == nil && m.Subtype == "ccstub_child" {
				pids <- m.PID
				return
			}
		}
		pids <- 0
	}()
	select {
	case grandchild = <-pids:
	case <-time.After(procBound):
		t.Fatal("the stub never reported its grandchild")
	}
	if grandchild == 0 {
		t.Fatal("the stub ended before reporting its grandchild")
	}
	return tree, grandchild
}

// waitDead polls (bounded, no fixed sleep as the assertion) until pid is gone.
func waitDead(t *testing.T, pid int, what string) {
	t.Helper()
	deadline := time.Now().Add(procBound)
	for pidAlive(pid) {
		if time.Now().After(deadline) {
			t.Fatalf("%s (pid %d) is still alive", what, pid)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// waitReturns fails unless tree.wait returns within the bound.
func waitReturns(t *testing.T, tree procTree) int {
	t.Helper()
	got := make(chan int, 1)
	go func() { got <- tree.wait() }()
	select {
	case c := <-got:
		return c
	case <-time.After(procBound):
		t.Fatal("wait did not return")
		return 0
	}
}

func TestTreeKillKillsGrandchild(t *testing.T) {
	tree, gc := startStubTree(t, true)
	if !pidAlive(gc) {
		t.Fatalf("the grandchild %d is not alive before the kill", gc)
	}
	tree.kill()
	// Before wait: wait also sweeps the tree, which would hide a kill that
	// reached only the direct child.
	waitDead(t, gc, "the grandchild")
	waitReturns(t, tree)
}

// The child ends by itself and leaves its own child behind: wait must end it.
func TestWaitEndsDescendantsOfAnExitedChild(t *testing.T) {
	tree, gc := startStubTreeThen(t, true, ccstub.Exit(0))
	waitReturns(t, tree)
	waitDead(t, gc, "the grandchild left behind")
}

func TestKillIdempotentAndWaitReturns(t *testing.T) {
	tree, _ := startStubTree(t, false)
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); tree.kill() }()
	}
	wg.Wait()
	tree.kill()
	first := waitReturns(t, tree)
	tree.kill() // after wait: must neither panic nor touch a closed handle
	if again := waitReturns(t, tree); again != first {
		t.Fatalf("a second wait returned %d, the first %d", again, first)
	}
}

func TestStartFailureKillsProcessFixedText(t *testing.T) {
	cmd := exec.Command(filepath.Join(t.TempDir(), "no-such-claude"))
	tree, err := startProc(cmd)
	if tree != nil || err == nil || err.Error() != "cannot start the Claude process" {
		t.Fatalf("startProc = (%v, %v), want (nil, the fixed start text)", tree, err)
	}
}

func TestSessionOwnsItsProcessTree(t *testing.T) {
	s, _ := spawnStub(t, ccstub.Script{Steps: []ccstub.Step{ccstub.Hang()}})
	if _, ok := s.tree.(interface{ ownsTree() }); !ok {
		t.Fatalf("the session child is a %T: it does not own its process tree", s.tree)
	}
}

// Pdeathsig is tied to the OS thread that started the child, so the start must
// never run on a goroutine that locks its thread and then exits.
func TestNoLockOSThreadInPackage(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("no sources found: %v", err)
	}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), f, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "LockOSThread" {
					t.Errorf("%s calls LockOSThread: a process started from such a goroutine can be killed with its thread", f)
				}
			}
			return true
		})
	}
}
