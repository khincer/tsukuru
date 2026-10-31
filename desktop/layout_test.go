package main

import (
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// DS-6.S2: Wails is pinned to exactly v3.0.0 and the toolchain line is fixed.
func TestGoModPinsWailsExactly(t *testing.T) {
	mod := readFile(t, "go.mod")
	if !regexp.MustCompile(`(?m)^\s*github\.com/wailsapp/wails/v3 v3\.0\.0$`).MatchString(mod) {
		t.Errorf("go.mod must require github.com/wailsapp/wails/v3 v3.0.0 exactly:\n%s", mod)
	}
	if !regexp.MustCompile(`(?m)^go 1\.27\.3$`).MatchString(mod) {
		t.Errorf("go.mod must say `go 1.27.3`:\n%s", mod)
	}
	if !regexp.MustCompile(`(?m)^replace tsukuru/node => \.\./node$`).MatchString(mod) {
		t.Errorf("go.mod must replace tsukuru/node => ../node:\n%s", mod)
	}
}

// DS-6.S5: the Node module must never depend on Wails.
func TestNodeGoModHasNoWails(t *testing.T) {
	if mod := readFile(t, "../node/go.mod"); strings.Contains(mod, "wailsapp") {
		t.Errorf("node/go.mod must not mention Wails:\n%s", mod)
	}
}

// DS-6.S4: the copied client is never tracked.
func TestDistCopyIsGitIgnored(t *testing.T) {
	out, err := exec.Command("git", "check-ignore", "internal/webdist/dist").CombinedOutput()
	if err != nil {
		t.Errorf("internal/webdist/dist is not git-ignored: %v %s", err, out)
	}
}
