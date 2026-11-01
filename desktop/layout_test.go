package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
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

// DT-6.S3: go-winres is pinned to one exact version, as a tool of this module.
func TestGoModPinsGoWinresExactlyAsATool(t *testing.T) {
	mod := readFile(t, "go.mod")
	if !regexp.MustCompile(`(?m)^tool github\.com/tc-hib/go-winres$`).MatchString(mod) {
		t.Errorf("go.mod must carry `tool github.com/tc-hib/go-winres`:\n%s", mod)
	}
	if !regexp.MustCompile(`(?m)^\s*github\.com/tc-hib/go-winres v0\.3\.3( // indirect)?$`).MatchString(mod) {
		t.Errorf("go.mod must require go-winres at an exact release:\n%s", mod)
	}
}

// DT-6.S1: build.ps1 runs the pinned tool through `go run`, never an unpinned
// `@version` or `@latest`.
func TestBuildScriptRunsGoWinresThroughGoRun(t *testing.T) {
	ps := readFile(t, "build.ps1")
	if !strings.Contains(ps, "go run github.com/tc-hib/go-winres make") {
		t.Errorf("build.ps1 must run `go run github.com/tc-hib/go-winres make`")
	}
	if strings.Contains(ps, "go-winres@") {
		t.Error("build.ps1 must use the go.mod pin, not an @version")
	}
}

// DT-6.S2: the generated resource object is ignored and never tracked.
func TestSysoIsIgnoredAndNeverTracked(t *testing.T) {
	if out, err := exec.Command("git", "check-ignore", "rsrc_windows_amd64.syso").CombinedOutput(); err != nil {
		t.Errorf("*.syso is not git-ignored: %v %s", err, out)
	}
	out, err := exec.Command("git", "ls-files", "--", "*.syso").CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "" {
		t.Errorf("a .syso is tracked: %v %q", err, out)
	}
}

// D10: Wails loads the icon from resource group 3, and the resource file holds
// the branded .ico and nothing else (no manifest).
func TestWinresDescribesIconGroupThree(t *testing.T) {
	var doc map[string]map[string]map[string]string
	if err := json.Unmarshal([]byte(readFile(t, "winres/winres.json")), &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc) != 1 {
		t.Errorf("winres.json must hold only RT_GROUP_ICON, got %d types", len(doc))
	}
	icon := doc["RT_GROUP_ICON"]["#3"]["0000"]
	if icon == "" {
		t.Fatal(`winres.json needs RT_GROUP_ICON -> "#3" -> "0000" -> icon path`)
	}
	want, err := os.ReadFile("internal/brand/assets/tsukuru.ico")
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join("winres", icon))
	if err != nil || !bytes.Equal(got, want) {
		t.Errorf("winres icon %q is not internal/brand/assets/tsukuru.ico (%v)", icon, err)
	}
}
