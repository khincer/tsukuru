package claude

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tsukuru/node/internal/provider/claude/ccstub"
)

const wantRefusal = "Claude Code version not supported; Tsukuru needs >= 2.1.310, < 3.0.0 (check TSUKURU_CLAUDE_BIN)"

// stubBin activates the ccstub for children of this test (the stub is this
// test binary) and returns its path and the log path.
func stubBin(t *testing.T, sc ccstub.Script) (bin, log string) {
	t.Helper()
	dir := t.TempDir()
	raw, err := sc.Encode()
	if err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(dir, "script.json")
	if err := os.WriteFile(script, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	log = filepath.Join(dir, "log.jsonl")
	for _, kv := range ccstub.Env(script, log) {
		k, v, _ := strings.Cut(kv, "=")
		t.Setenv(k, v)
	}
	return os.Args[0], log
}

func probe(t *testing.T, sc ccstub.Script) error {
	t.Helper()
	bin, _ := stubBin(t, sc)
	return checkVersion(context.Background(), bin)
}

func TestVersionAccepts(t *testing.T) {
	for _, v := range []string{
		"2.1.310",
		"2.1.312 (Claude Code)", // live format, LC3
		"2.9.0",
		"2.99.999",
		"2.1.310 trailing text 9.9.9",
		"Claude Code 2.1.400\nsecond line",
	} {
		t.Run(v, func(t *testing.T) {
			if err := probe(t, ccstub.Script{Version: v}); err != nil {
				t.Fatalf("version %q refused: %v", v, err)
			}
		})
	}
}

func TestVersionRefusesBelowAboveUnparsable(t *testing.T) {
	for _, v := range []string{
		"2.1.309",
		"2.1.0",
		"2.0.99999",
		"1.9.9999",
		"3.0.0",
		"3.1.312 (Claude Code)",
		"10.1.312",
		" ", // the stub turns "" into its default version, so use blank text
		"no version here",
		"2.1",
		"v2",
		"99999999999999999999.1.1",
	} {
		t.Run(v, func(t *testing.T) {
			if err := probe(t, ccstub.Script{Version: v}); err == nil || err != errVersion {
				t.Fatalf("version %q: err = %v, want the version refusal", v, err)
			}
		})
	}
}

func TestVersionRefusesMissingBinaryNonZeroExitTimeout(t *testing.T) {
	t.Run("missing binary", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "no-such-claude")
		if err := checkVersion(context.Background(), missing); err != errVersion {
			t.Fatalf("err = %v, want the version refusal", err)
		}
	})
	t.Run("not executable", func(t *testing.T) {
		notExe := filepath.Join(t.TempDir(), "claude.txt")
		if err := os.WriteFile(notExe, []byte("2.1.312"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := checkVersion(context.Background(), notExe); err != errVersion {
			t.Fatalf("err = %v, want the version refusal", err)
		}
	})
	t.Run("non-zero exit with an in-range version", func(t *testing.T) {
		if err := probe(t, ccstub.Script{Version: "2.1.312 (Claude Code)", VersionExit: 3}); err != errVersion {
			t.Fatalf("err = %v, want the version refusal", err)
		}
	})
	t.Run("timeout", func(t *testing.T) {
		old := versionTimeout
		versionTimeout = 300 * time.Millisecond
		t.Cleanup(func() { versionTimeout = old })
		bin, _ := stubBin(t, ccstub.Script{})
		t.Setenv(ccstub.EnvGrandchild, "1") // the stub sleeps instead of answering --version
		start := time.Now()
		err := checkVersion(context.Background(), bin)
		if err != errVersion {
			t.Fatalf("err = %v, want the version refusal", err)
		}
		if d := time.Since(start); d > 10*time.Second {
			t.Fatalf("the probe took %v; the timeout did not apply", d)
		}
	})
	t.Run("context already cancelled", func(t *testing.T) {
		bin, _ := stubBin(t, ccstub.Script{Version: "2.1.312"})
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if err := checkVersion(ctx, bin); err != errVersion {
			t.Fatalf("err = %v, want the version refusal", err)
		}
	})
}

func TestVersionRefusalTextExactAndNoEcho(t *testing.T) {
	if errVersion.Error() != wantRefusal {
		t.Fatalf("refusal text = %q, want %q", errVersion.Error(), wantRefusal)
	}
	t.Setenv("ANTHROPIC_API_KEY", envSecret)
	for name, sc := range map[string]ccstub.Script{
		"below":     {Version: "2.1.309 PRINTED-MARKER"},
		"above":     {Version: "3.4.5 PRINTED-MARKER"},
		"garbage":   {Version: "PRINTED-MARKER"},
		"non-zero":  {Version: "2.1.312 PRINTED-MARKER", VersionExit: 9},
		"exit-code": {Version: "", VersionExit: 1},
	} {
		t.Run(name, func(t *testing.T) {
			err := probe(t, sc)
			if err == nil || err.Error() != wantRefusal {
				t.Fatalf("err = %v, want exactly %q", err, wantRefusal)
			}
			for _, leak := range []string{"PRINTED-MARKER", "2.1.309", "3.4.5", envSecret, os.Args[0], "exit status"} {
				if strings.Contains(err.Error(), leak) {
					t.Errorf("refusal echoes %q", leak)
				}
			}
		})
	}
	t.Run("missing binary does not echo the path", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "no-such-claude")
		err := checkVersion(context.Background(), missing)
		if err == nil || err.Error() != wantRefusal || strings.Contains(err.Error(), "no-such-claude") {
			t.Fatalf("err = %v, want exactly the refusal without the path", err)
		}
	})
}

func TestVersionOutputCappedAt4KiB(t *testing.T) {
	filler := strings.Repeat("x", 4096)
	t.Run("version past the cap is not seen", func(t *testing.T) {
		if err := probe(t, ccstub.Script{Version: filler + " 2.1.312"}); err != errVersion {
			t.Fatalf("err = %v, want the version refusal: the cap was ignored", err)
		}
	})
	t.Run("version inside the cap is accepted with a huge tail", func(t *testing.T) {
		if err := probe(t, ccstub.Script{Version: "2.1.312 " + strings.Repeat("y", 1<<20)}); err != nil {
			t.Fatalf("err = %v, want accepted (the tail beyond the cap is drained and dropped)", err)
		}
	})
	t.Run("last bytes inside the cap still count", func(t *testing.T) {
		if err := probe(t, ccstub.Script{Version: strings.Repeat(" ", 4096-len("2.1.312")) + "2.1.312"}); err != nil {
			t.Fatalf("err = %v, want accepted: the cap is 4096 bytes inclusive", err)
		}
	})
}

func TestVersionProbeEnvStripsTsukuruNames(t *testing.T) {
	t.Setenv("TSUKURU_TOKEN", envSecret)
	t.Setenv("tsukuru_lower", envSecret)
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	bin, log := stubBin(t, ccstub.Script{Version: "2.1.312 (Claude Code)"})
	if err := checkVersion(context.Background(), bin); err != nil {
		t.Fatal(err)
	}
	lg, err := ccstub.ReadLog(log)
	if err != nil {
		t.Fatal(err)
	}
	if len(lg.Args) != 1 || lg.Args[0] != "--version" {
		t.Errorf("argv = %q, want [--version]", lg.Args)
	}
	names := strings.ToUpper(strings.Join(lg.EnvNames, ","))
	if strings.Contains(names, "TSUKURU_") {
		t.Errorf("a TSUKURU_* name reached the probe: %v", lg.EnvNames)
	}
	if !strings.Contains(names, "CLAUDE_CONFIG_DIR") {
		t.Errorf("CLAUDE_CONFIG_DIR must pass: %v", lg.EnvNames)
	}
}
