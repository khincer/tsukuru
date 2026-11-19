package api

import (
	"bytes"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeGhEnv, when set, makes this test binary act as gh: its value is the mode (see runFakeGh).
const fakeGhEnv = "TSUKURU_FAKE_GH"

// TestMain lets the test binary stand in for gh, so a fake needs no shell and a hanging one is the
// direct child the handler kills. No test may reach a real gh (it would use the network and the
// machine's GitHub sign-in): ghProgram names nothing until a test installs the fake.
func TestMain(m *testing.M) {
	if mode, ok := os.LookupEnv(fakeGhEnv); ok {
		os.Exit(runFakeGh(mode))
	}
	ghProgram = "tsukuru-test-no-gh"
	code := m.Run()
	if fakeGhDir != "" {
		os.RemoveAll(fakeGhDir)
	}
	os.Exit(code)
}

// runFakeGh records its arguments in TSUKURU_FAKE_GH_ARGS, then: "login" prints a login, "token"
// prints a token, "signedout" exits 1, "hang" never answers.
func runFakeGh(mode string) int {
	if p := os.Getenv(fakeGhEnv + "_ARGS"); p != "" {
		_ = os.WriteFile(p, []byte(strings.Join(os.Args[1:], " ")), 0o600)
	}
	switch mode {
	case "login":
		fmt.Println("octocat")
	case "token":
		fmt.Println("gho_s3cr3tSENTINEL")
	case "hang":
		time.Sleep(time.Minute)
	default:
		return 1
	}
	return 0
}

var (
	fakeGhOnce sync.Once
	fakeGhDir  string
	fakeGhErr  error
)

// fakeGh points ghProgram at a copy of this test binary named gh, acting in mode. It returns the
// file the fake writes its arguments to.
func fakeGh(t *testing.T, mode string) string {
	t.Helper()
	fakeGhOnce.Do(func() { fakeGhDir, fakeGhErr = copyAsGh() })
	if fakeGhErr != nil {
		t.Fatal(fakeGhErr)
	}
	args := filepath.Join(t.TempDir(), "args.txt")
	t.Setenv(fakeGhEnv, mode)
	t.Setenv(fakeGhEnv+"_ARGS", args)
	old := ghProgram
	ghProgram = filepath.Join(fakeGhDir, "gh")
	t.Cleanup(func() { ghProgram = old })
	return args
}

func copyAsGh() (string, error) {
	self, err := os.Executable()
	if err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp("", "tsukuru-fake-gh")
	if err != nil {
		return "", err
	}
	name := "gh"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	src, err := os.Open(self)
	if err != nil {
		return dir, err
	}
	defer src.Close()
	dst, err := os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o700)
	if err != nil {
		return dir, err
	}
	if _, err := io.Copy(dst, src); err != nil {
		dst.Close()
		return dir, err
	}
	return dir, dst.Close()
}

func ghRepo(t *testing.T) string {
	t.Helper()
	repoEnv(t, repoGlobal)
	dir := t.TempDir()
	gitIn(t, dir, "init", "-b", "main")
	return dir
}

func TestGhUser(t *testing.T) {
	args := fakeGh(t, "login")
	b, _ := newRig(t).repoOf(ghRepo(t))
	if !eq(b.GitHubUser, "octocat") {
		t.Fatalf("github_user %v, want octocat", b.GitHubUser)
	}
	got, err := os.ReadFile(args)
	if err != nil {
		t.Fatal(err)
	}
	if a := string(got); a != "api user --jq .login" {
		t.Fatalf("gh ran with %q, want exactly api user --jq .login", a)
	}
}

func TestGhAbsent(t *testing.T) {
	b, _ := newRig(t).repoOf(ghRepo(t)) // ghProgram names nothing on this machine
	if b.GitHubUser != nil || !b.Git {
		t.Fatalf("no gh: github_user absent, the rest served: %+v", b)
	}
}

func TestGhSignedOut(t *testing.T) {
	fakeGh(t, "signedout")
	b, _ := newRig(t).repoOf(ghRepo(t))
	if b.GitHubUser != nil {
		t.Fatalf("signed out: github_user %v, want absent", *b.GitHubUser)
	}
}

// Whatever gh prints that is not a login (here a token) is dropped, and never logged.
func TestGhNotALogin(t *testing.T) {
	fakeGh(t, "token")
	var logs bytes.Buffer
	g := newRig(t)
	c := cfg()
	c.Log = slog.New(slog.NewTextHandler(&logs, nil))
	g.srv = New(c, g.svc, g.st, g.p)
	b, rec := g.repoOf(ghRepo(t))
	if b.GitHubUser != nil {
		t.Fatalf("github_user %v, want absent", *b.GitHubUser)
	}
	if strings.Contains(rec.Body.String()+logs.String(), "s3cr3t") {
		t.Fatalf("the token reached the body or the log: %s %s", rec.Body, logs.String())
	}
}

func TestGhHangIsBounded(t *testing.T) {
	fakeGh(t, "hang")
	old := ghTimeout
	ghTimeout = 300 * time.Millisecond
	t.Cleanup(func() { ghTimeout = old })
	dir := ghRepo(t)
	start := time.Now()
	b, _ := newRig(t).repoOf(dir)
	if el := time.Since(start); el > 10*time.Second {
		t.Fatalf("a hanging gh held the answer for %v", el)
	}
	if b.GitHubUser != nil || !b.Git || !eq(b.Branch, "main") {
		t.Fatalf("a slow gh costs github_user only: %+v", b)
	}
}
