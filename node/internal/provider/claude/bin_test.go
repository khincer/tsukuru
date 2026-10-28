package claude

import (
	"errors"
	"strings"
	"testing"
)

const (
	npmShim    = `C:\Users\u\AppData\Roaming\npm\claude.cmd`
	nativeExe  = `C:\Users\u\.local\bin\claude.exe`
	envSecret  = "s3cr3t-env-value"
	envBinName = "TSUKURU_CLAUDE_BIN"
)

// getenvOf returns a getenv that only knows TSUKURU_CLAUDE_BIN.
func getenvOf(bin string) func(string) string {
	return func(k string) string {
		if k == envBinName {
			return bin
		}
		return ""
	}
}

// noLookPath fails the test when the resolver searches PATH.
func noLookPath(t *testing.T) func(string) (string, error) {
	t.Helper()
	return func(string) (string, error) {
		t.Error("LookPath must not be called when TSUKURU_CLAUDE_BIN is set")
		return "", errors.New("unexpected")
	}
}

func TestResolveBinRefusesCmdBat(t *testing.T) {
	for _, bin := range []string{
		npmShim,
		`C:\x\claude.bat`,
		`C:\x\CLAUDE.CMD`,
		`C:\x\Claude.Bat`,
		`claude.cmd`,
		"  " + npmShim + "  ",
	} {
		t.Run(bin, func(t *testing.T) {
			got, err := resolveBin(getenvOf(bin), noLookPath(t))
			if !errors.Is(err, errShim) {
				t.Fatalf("resolveBin(%q) = %q, %v; want the shim refusal", bin, got, err)
			}
			if got != "" {
				t.Fatalf("a refusal must return no path, got %q", got)
			}
		})
	}
}

func TestResolveBinRefusesLookPathCmd(t *testing.T) {
	for _, found := range []string{npmShim, `C:\x\claude.BAT`} {
		t.Run(found, func(t *testing.T) {
			lp := func(name string) (string, error) {
				if name != "claude" {
					t.Errorf("LookPath(%q), want \"claude\"", name)
				}
				return found, nil
			}
			_, err := resolveBin(getenvOf(""), lp)
			if !errors.Is(err, errShim) {
				t.Fatalf("resolveBin = %v, want the shim refusal for the resolved path", err)
			}
		})
	}
}

func TestShimRefusalTextNamesNpmShimNoPathNoEnv(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", envSecret)
	_, err := resolveBin(getenvOf(npmShim), noLookPath(t))
	if err == nil {
		t.Fatal("no refusal")
	}
	msg := err.Error()
	for _, want := range []string{"claude.cmd", "npm", "TSUKURU_CLAUDE_BIN", "native"} {
		if !strings.Contains(msg, want) {
			t.Errorf("refusal %q does not mention %q", msg, want)
		}
	}
	for _, leak := range []string{"AppData", "Users", `\`, envSecret, "Roaming"} {
		if strings.Contains(msg, leak) {
			t.Errorf("refusal %q echoes %q", msg, leak)
		}
	}
	// The same text for a path found through LookPath.
	_, err2 := resolveBin(getenvOf(""), func(string) (string, error) { return npmShim, nil })
	if err2 == nil || err2.Error() != msg {
		t.Errorf("LookPath refusal = %v, want the identical text", err2)
	}
}

func TestNativeExeAccepted(t *testing.T) {
	t.Run("env override", func(t *testing.T) {
		got, err := resolveBin(getenvOf(nativeExe), noLookPath(t))
		if err != nil || got != nativeExe {
			t.Fatalf("resolveBin = %q, %v; want %q", got, err, nativeExe)
		}
	})
	t.Run("extensionless and tricky names", func(t *testing.T) {
		for _, bin := range []string{`/usr/local/bin/claude`, `C:\x\claude.cmd.exe`, `C:\x\cmd`, `C:\x\claude.bat.d\claude`} {
			got, err := resolveBin(getenvOf(bin), noLookPath(t))
			if err != nil || got != bin {
				t.Errorf("resolveBin(%q) = %q, %v; want accepted", bin, got, err)
			}
		}
	})
	t.Run("lookpath exe", func(t *testing.T) {
		got, err := resolveBin(getenvOf(""), func(string) (string, error) { return nativeExe, nil })
		if err != nil || got != nativeExe {
			t.Fatalf("resolveBin = %q, %v; want %q", got, err, nativeExe)
		}
	})
	t.Run("lookpath miss is the single version refusal", func(t *testing.T) {
		_, err := resolveBin(getenvOf(""), func(string) (string, error) { return "", errors.New("not found: " + envSecret) })
		if !errors.Is(err, errVersion) {
			t.Fatalf("resolveBin = %v, want the version refusal", err)
		}
		if strings.Contains(err.Error(), envSecret) {
			t.Fatal("the LookPath error text leaked")
		}
	})
}
